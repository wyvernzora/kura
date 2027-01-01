"""Runs the server over HTTP against an invented shop, whose services and contracts change under it."""

import asyncio
import json
import socket
import sys
import threading
import time
from contextlib import asynccontextmanager, suppress
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import unquote

import pytest
from fastmcp import Client

import server

pytestmark = pytest.mark.anyio

NAME = {"in": "path", "name": "name", "required": True, "schema": {"type": "string", "minLength": 1}}
ANSWER = {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object"}}}}}
LINE = {"type": "object", "required": ["item"], "properties": {"item": {"type": "string"}}}
OPEN = {"type": "object", "properties": {"street": {"type": "string"}}, "additionalProperties": True}
ORDER = {
    "type": "object",
    "additionalProperties": False,
    "properties": {
        "lines": {"type": "array", "items": LINE},
        "labels": {"type": "object", "additionalProperties": {"type": "string"}},
        "address": OPEN,
    },
}
ORDER_BODY = {"content": {"application/json": {"schema": ORDER}}}


def contract(description, **operations):
    paths = {}
    for operation_id, (method, path, operation) in operations.items():
        paths.setdefault(path, {})[method] = {"operationId": operation_id, "responses": ANSWER} | operation
    return {
        "openapi": "3.0.3",
        "info": {"title": "t", "version": "1", "description": description},
        "paths": paths,
    }


SHOP = contract(
    "About the shop.",
    get_fruit=("get", "/shop/fruit/{name}", {"parameters": [NAME]}),
    order_fruit=("post", "/shop/fruit/{name}/order", {"parameters": [NAME], "requestBody": ORDER_BODY}),
)
STOCK = contract("About the stock.", get_stock=("get", "/stock", {}))


class Origin(BaseHTTPRequestHandler):
    def do_GET(self):
        length = int(self.headers.get("Content-Length", 0))
        self.server.requests.append((self.path, self.rfile.read(length)))
        status, body = self.server.answers.get(self.path, (502, {"kind": "backend_unavailable", "message": "down"}))
        if status is None:
            return
        if callable(body):
            body = body()
        raw = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    do_POST = do_GET

    def log_message(self, *_):
        pass


@pytest.fixture
def anyio_backend():
    return "asyncio"


@pytest.fixture
def origin(monkeypatch):
    monkeypatch.setattr(server, "RETRY_SECONDS", 0.05)
    monkeypatch.setattr(server, "REFRESH_SECONDS", 0.05)
    with ThreadingHTTPServer(("127.0.0.1", 0), Origin) as http:
        http.requests, http.answers = [], {"/shop.json": (200, SHOP), "/stock.json": (200, STOCK)}
        threading.Thread(target=http.serve_forever, daemon=True).start()
        yield http
        http.shutdown()


def configure(origin):
    """Returns a configuration for the server and the address that it will have."""
    with socket.socket() as free:
        free.bind(("127.0.0.1", 0))
        port = free.getsockname()[1]
    config = {"name": "shop", "port": port, "path": "/tools"}
    config["origin"] = f"http://127.0.0.1:{origin.server_port}"
    config["contracts"] = {"shop": "/shop.json", "stock": "/stock.json"}
    return config, f"http://127.0.0.1:{port}/tools"


@asynccontextmanager
async def serving(origin):
    """Yields the address of the server, which need not answer yet."""
    config, url = configure(origin)
    task = asyncio.create_task(server.serve(config))
    try:
        yield url
    finally:
        task.cancel()
        with suppress(asyncio.CancelledError):
            await task


async def catalog(url):
    async with Client(url) as client:
        return {tool.name for tool in await client.list_tools()}


async def eventually(check, want):
    for _ in range(100):
        got = None
        with suppress(Exception):
            got = await check()
        if got == want:
            return
        await asyncio.sleep(0.05)
    raise AssertionError(f"got {got}, want {want}")


@pytest.fixture
async def call(origin):
    """Calls a tool of the running server and returns the raw result."""
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})

        async def call(name, arguments):
            async with Client(url) as client:
                return await client.call_tool_mcp(name, arguments)

        yield call


def error(result):
    assert result.is_error and result.structured_content is None, result
    return result.content[0].text


async def test_serves_nothing_until_every_contract_is_there(origin):
    del origin.answers["/stock.json"]
    async with serving(origin) as url:
        await eventually(lambda: asyncio.sleep(0, [path for path, _ in origin.requests].count("/stock.json") > 2), True)
        with pytest.raises(Exception, match="connect"):
            await catalog(url)
        origin.answers["/stock.json"] = 200, STOCK
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})


async def test_follows_a_changed_contract_and_keeps_the_last_good_one(origin):
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})
        # The other service is down, which must not hold the change up.
        del origin.answers["/shop.json"]
        origin.answers["/stock.json"] = 200, contract("New.", count_stock=("get", "/stock", {}))
        now = {"get_fruit", "order_fruit", "count_stock"}
        await eventually(lambda: catalog(url), now)
        async with Client(url) as client:
            assert client.instructions == "About the shop.\n\nNew."

        for broken in (503, contract("Not ready.")), (200, {}), (200, b"<html>"):
            origin.answers["/stock.json"] = broken
            origin.requests.clear()
            await eventually(lambda: asyncio.sleep(0, len(origin.requests) > 4), True)
            assert await catalog(url) == now


async def test_goes_on_after_a_contract_without_a_description(origin):
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})
        for description, name in (None, "count_stock"), ("New.", "weigh_stock"):
            origin.answers["/stock.json"] = 200, contract(description, **{name: ("get", "/stock", {})})
            await eventually(lambda name=name: catalog(url), {"get_fruit", "order_fruit", name})


async def test_reports_a_parameter_that_it_cannot_read(origin, capfd):
    lost = {"parameters": [{"$ref": "#/components/parameters/lost"}]}
    origin.answers["/stock.json"] = 200, contract("Lost.", get_stock=("get", "/stock", lost))
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})
    assert "components/parameters/lost" in capfd.readouterr().err


async def test_describes_the_operations(origin):
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})
        async with Client(url) as client:
            tools = {tool.name: tool for tool in await client.list_tools()}
            assert client.instructions == "About the shop.\n\nAbout the stock."
    assert [tool.output_schema for tool in tools.values()] == [None] * 3
    assert [tool.input_schema.get("additionalProperties") for tool in tools.values()] == [False] * 3
    assert tools["get_fruit"].annotations.read_only_hint is True
    assert tools["order_fruit"].annotations is None


@pytest.mark.parametrize(
    ("arguments", "unknown"),
    [
        ({"force": True}, "$: Additional properties are not allowed ('force' was unexpected)"),
        (
            {"lines": [{"item": "fig", "gift": True}]},
            "$.lines[0]: Additional properties are not allowed ('gift' was unexpected)",
        ),
    ],
)
async def test_refuses_unknown_arguments(origin, call, arguments, unknown):
    assert unknown in error(await call("order_fruit", {"name": "fig"} | arguments))
    assert not [path for path, _ in origin.requests if "order" in path]


async def test_passes_listed_arguments_and_free_form_maps_on(origin, call):
    origin.answers["/shop/fruit/fig/order"] = 200, {"ok": None}
    body = {"lines": [{"item": "fig"}], "labels": {"any": "thing"}, "address": {"street": "a", "floor": 2}}
    result = await call("order_fruit", {"name": "fig"} | body)
    assert result.structured_content == {"ok": None} and json.loads(result.content[0].text) == {"ok": None}
    assert json.loads(dict(origin.requests)["/shop/fruit/fig/order"]) == body


@pytest.mark.parametrize("name", ["kind:fig", "a?b#c%d&e=f", "%41", "いちじく"])
async def test_sends_a_path_argument_as_one_segment(origin, call, name):
    origin.requests.clear()
    await call("get_fruit", {"name": name})
    [path] = [path for path, _ in origin.requests if path not in origin.answers]
    *route, segment = path.split("/")
    assert (route, unquote(segment)) == (["", "shop", "fruit"], name) and "?" not in segment


@pytest.mark.parametrize("name", ["", "a/b", "a\\b", "a%2Fb", "a%252Fb", ".", "..", "%2E%2e"])
async def test_sends_nothing_for_a_path_argument_that_could_select_another_route(origin, call, name):
    origin.requests.clear()
    error(await call("get_fruit", {"name": name}))
    assert not [path for path, _ in origin.requests if path not in origin.answers]


@pytest.mark.parametrize(
    ("sent", "want"),
    [
        (
            {"id": "1", "state": "done", "small": [1], "result": ["é" * 50] * 2000},
            {"id": "1", "state": "done", "small": [1], "result": {"omittedBytes": 206001}},
        ),
        (["x" * 200_000], {"result": {"omittedBytes": 200_004}}),
        ({str(n): n for n in range(20_000)}, {}),
    ],
)
async def test_bounds_large_answers(origin, call, sent, want):
    origin.answers["/stock"] = 200, sent
    result = await call("get_stock", {})
    assert not result.is_error
    assert result.structured_content == want | {"_omitted": server.OMITTED}
    assert json.loads(result.content[0].text) == result.structured_content


async def test_bounds_only_answers_that_can_be_had_again(origin, call):
    sent = {"token": "t", "plan": ["x" * 1000] * 140}
    origin.answers["/stock"] = origin.answers["/shop/fruit/fig/order"] = 200, sent
    whole = await call("order_fruit", {"name": "fig"})
    assert whole.structured_content == sent and json.loads(whole.content[0].text) == sent
    bounded = await call("get_stock", {})
    assert bounded.structured_content == {
        "token": "t",
        "plan": {"omittedBytes": 140_421},
        "_omitted": server.OMITTED,
    }


async def test_leads_on_from_a_cut_answer_that_cannot_be_narrowed(origin):
    advice = "If the result is left out, ask the driver what was skipped."
    delivery = {"parameters": [NAME], "description": advice}
    origin.answers["/stock.json"] = 200, contract("Out.", get_delivery=("get", "/deliveries/{name}", delivery))
    skipped = [{"item": "fig", "reason": "x" * 1000}] * 200
    origin.answers["/deliveries/7"] = 200, {"id": "7", "state": "succeeded", "result": {"skipped": skipped}}
    async with serving(origin) as url:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_delivery"})
        async with Client(url) as client:
            [tool] = [tool for tool in await client.list_tools() if tool.name == "get_delivery"]
            answer = (await client.call_tool_mcp("get_delivery", {"name": "7"})).structured_content
    marker = answer.pop("_omitted")
    assert answer["id"] == "7" and answer["state"] == "succeeded" and answer["result"].keys() == {"omittedBytes"}
    assert "incomplete" in marker and "description" in marker
    assert advice in tool.description


async def test_leaves_an_answer_within_the_budget_alone(origin, call):
    sent = {"items": ["x" * 1000] * 130}
    origin.answers["/stock"] = 200, sent
    assert (await call("get_stock", {})).structured_content == sent


async def test_passes_the_error_of_a_service_on(origin, call):
    sent = {"kind": "slow", "message": "wait", "data": {"n": 1}}
    origin.answers["/stock"] = 429, sent
    assert json.loads(error(await call("get_stock", {}))) == sent


@pytest.mark.parametrize("answer", [(None, None), (404, b"404 page not found"), (500, ["kind"])])
async def test_reports_a_service_without_an_error_of_its_own_as_unavailable(origin, call, answer):
    origin.answers["/stock"] = answer
    body = json.loads(error(await call("get_stock", {})))
    assert body["kind"] == "backend_unavailable" and body["message"]


async def test_bounds_large_errors(origin, call):
    origin.answers["/stock"] = 400, {"kind": "bad", "message": "no", "data": ["x" * 200_000]}
    text = error(await call("get_stock", {}))
    assert len(text) < 1000 and json.loads(text)["kind"] == "bad"


async def test_logs_one_line_for_each_call_without_its_content(origin, call, capfd):
    origin.answers["/shop/fruit/secret"] = 200, {"secret": 1}
    capfd.readouterr()
    await call("get_fruit", {"name": "secret"})
    await call("get_stock", {})
    await call("get_fruit", {"name": "secret", "secret": 1})
    await call("get_secret", {})
    lines = [json.loads(line) for line in capfd.readouterr().err.splitlines()]
    calls = [(line["level"], line["tool"], line["outcome"]) for line in lines if "tool" in line]
    assert calls == [
        ("INFO", "get_fruit", "ok"),
        ("WARN", "get_stock", "backend_unavailable"),
        ("WARN", "get_fruit", "ValidationError"),
        ("WARN", "get_secret", "NotFoundError"),
    ]
    assert all(
        line["duration_ms"] >= 0 and "secret" not in str(line | {"tool": ""}) for line in lines if "tool" in line
    )


async def test_finishes_a_running_call_before_it_stops(origin):
    config, url = configure(origin)
    code = "import asyncio, json, sys, server; asyncio.run(server.serve(json.loads(sys.argv[1])))"
    process = await asyncio.create_subprocess_exec(sys.executable, "-c", code, json.dumps(config))

    def stop_and_answer():
        process.terminate()
        time.sleep(3)  # longer than the 2 seconds that FastMCP allows by default
        return {"ok": True}

    origin.answers["/stock"] = 200, stop_and_answer
    try:
        await eventually(lambda: catalog(url), {"get_fruit", "order_fruit", "get_stock"})
        # Only clients with the older handshake get their answer as a stream of sse_starlette.
        async with Client(url, mode="legacy") as client:
            await client.list_tools()  # the client would otherwise ask for them after the call
            assert (await client.call_tool_mcp("get_stock", {})).structured_content == {"ok": True}
        await asyncio.wait_for(process.wait(), 10)
    finally:
        with suppress(ProcessLookupError):  # it has ended
            process.kill()
        await process.wait()
