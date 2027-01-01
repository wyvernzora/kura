"""Serves the operations of the OpenAPI contracts in apis.toml as MCP tools."""

import asyncio
import json
import logging
import os
import sys
import time
import tomllib
from contextlib import suppress
from datetime import UTC, datetime
from pathlib import Path

import httpx2
from fastmcp import FastMCP
from fastmcp.exceptions import ToolError, ValidationError
from fastmcp.server.middleware import Middleware
from fastmcp.server.providers.openapi import OpenAPIProvider
from fastmcp.tools.base import ToolResult
from jsonschema import Draft202012Validator
from jsonschema.validators import extend
from mcp_types import ToolAnnotations
from pydantic_core import to_json
from sse_starlette.sse import AppStatus

# This logger reports failed calls with a traceback. This module logs them itself.
logging.getLogger("fastmcp.server.server").setLevel(logging.CRITICAL)
# The stream of a running call would otherwise end at once on SIGTERM.
AppStatus.disable_automatic_graceful_drain()

RETRY_SECONDS = 5
REFRESH_SECONDS = 30
BUDGET = 128 << 10
OMITTED = (
    "This answer is incomplete: each omittedBytes stands for a value that was too large. Do not act on what is "
    "missing. If the operation has a filter or a page size, repeat it narrowed before you follow a cursor. If not, "
    "do what its description says, or stop and report."
)


def log(level, message, **fields):
    line = {"time": datetime.now(UTC).isoformat(), "level": level, "msg": message, "component": "mcp-v2"}
    print(json.dumps(line | fields), file=sys.stderr, flush=True)


def fit(answer):
    """Replaces the largest top-level values by their size until the JSON fits the budget."""
    if len(to_json(answer)) <= BUDGET:
        return answer
    sizes = {key: len(to_json(value)) for key, value in answer.items()}
    answer = answer | {"_omitted": OMITTED}
    excess = len(to_json(answer)) - BUDGET
    for key in sorted(sizes, key=sizes.get, reverse=True):
        answer[key] = {"omittedBytes": sizes[key]}
        excess -= sizes[key] - len(to_json(answer[key]))
        if excess <= 0:
            return answer
    return {"_omitted": OMITTED}


def only_listed(validator, properties, instance, schema):
    """An object schema that lists properties admits no others, unless it says so.

    shortcut: members of an allOf refuse each other's properties, use
    unevaluatedProperties once a contract composes a request body.
    """
    keywords = Draft202012Validator.VALIDATORS
    yield from keywords["properties"](validator, properties, instance, schema)
    if "additionalProperties" not in schema:
        yield from keywords["additionalProperties"](validator, False, instance, schema)


Arguments = extend(Draft202012Validator, {"properties": only_listed})


class Calls(Middleware):
    """Checks the arguments of a call, bounds an answer that can be had again, and logs the outcome."""

    async def on_call_tool(self, context, call_next):
        name, started, outcome = context.message.name, time.monotonic(), "cancelled"
        try:
            if tool := await context.fastmcp_context.fastmcp.get_tool(name):
                errors = Arguments(tool.parameters).iter_errors(context.message.arguments or {})
                if problems := "; ".join(f"{error.json_path}: {error.message}" for error in errors):
                    raise ValidationError(f"Invalid arguments: {problems[:2000]}")
            result = await call_next(context)
            outcome = "ok"
            if not (tool.annotations and tool.annotations.read_only_hint):
                return result
            answer = result.structured_content or {"result": result.content}
            fitting = fit(answer)
            return result if fitting is answer else ToolResult(structured_content=fitting)
        except Exception as error:
            cause = error.__cause__ or error
            outcome = type(cause).__name__
            if not isinstance(cause, httpx2.HTTPError):
                raise
            body = {"kind": "backend_unavailable", "message": str(cause) or outcome}
            with suppress(AttributeError, ValueError):  # no response, or not JSON
                sent = cause.response.json()
                if isinstance(sent, dict) and "kind" in sent:
                    body = sent
            outcome = body["kind"]
            raise ToolError(to_json(fit(body)).decode()) from error
        finally:
            elapsed = round((time.monotonic() - started) * 1000)
            log("INFO" if outcome == "ok" else "WARN", "mcp tool call", tool=name, duration_ms=elapsed, outcome=outcome)


def shape(route, tool):
    tool.output_schema = None
    tool.parameters["additionalProperties"] = False
    if route.method == "GET":
        tool.annotations = ToolAnnotations(read_only_hint=True)


async def load(server, client, apis, loaded):
    """Takes over each contract that changed. One that cannot be loaded stays as it was."""
    for name, url in apis.items():
        try:
            response = await client.get(url, timeout=10)
            response.raise_for_status()
            if name not in loaded or loaded[name][0] != response.content:
                contract = response.json()
                provider = OpenAPIProvider(contract, client, mcp_component_fn=shape, forward_client_headers=False)
                loaded[name] = response.content, provider, contract["info"].get("description") or ""
                log("INFO", "contract loaded", api=name)
        except Exception as error:  # noqa: BLE001 - whatever is wrong with it, the others go on
            log("WARN", "contract not loaded", api=name, error=f"{type(error).__name__}: {error}"[:500])
    if complete := len(loaded) == len(apis):
        server.providers = [loaded[name][1] for name in apis]
        server.instructions = "\n\n".join(loaded[name][2] for name in apis)
    return complete


async def serve(config):
    server = FastMCP(config["name"], version=os.getenv("KURA_VERSION"), middleware=[Calls()])
    client = httpx2.AsyncClient(base_url=config["origin"], timeout=30, trust_env=False)
    contracts = server, client, config["contracts"], {}
    while not await load(*contracts):
        await asyncio.sleep(RETRY_SECONDS)

    async def refresh():
        while True:
            await asyncio.sleep(REFRESH_SECONDS)
            await load(*contracts)

    refreshing = asyncio.create_task(refresh())
    await server.run_http_async(
        show_banner=False,
        host="127.0.0.1",
        port=config["port"],
        path=config["path"],
        stateless_http=True,
        host_origin_protection=False,  # every request comes through the proxy
        uvicorn_config={"log_level": "warning", "timeout_graceful_shutdown": 10},
    )
    refreshing.cancel()


if __name__ == "__main__":
    asyncio.run(serve(tomllib.loads(Path(__file__).with_name("apis.toml").read_text())))
