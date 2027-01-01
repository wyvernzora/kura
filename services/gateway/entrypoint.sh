#!/bin/sh
# Gateway container entrypoint: Caddy, the MCP bridge and the MCP server for
# /mcp/v2 share one container.
#
# tini -g is PID 1 with all processes in its group. The wrapper tracks the PIDs
# of Caddy and the bridge and waits on them: `kill 0` would signal this shell
# too, and tini exits as soon as its immediate child does — so the container
# would tear down before either process finished draining.
set -eu

caddy run --config /etc/caddy/Caddyfile &
c=$!
kura-mcp-bridge --config /etc/kura/gateway.toml &
b=$!

# Nothing else depends on /mcp/v2, so its server may end without taking the Pod
# down. It is started again after a pause. The limit (in KiB) is on its data
# segment, so that one huge answer fails instead of using up the memory of the
# container. It bounds neither the whole process nor the container.
while :; do
	ulimit -d 163840
	/opt/kura-mcp/.venv/bin/python /opt/kura-mcp/server.py || true
	sleep 5
done &

stop() { kill -TERM "$c" "$b" 2>/dev/null || true; }
trap stop TERM INT

# Returns when Caddy or the bridge exits, or when a trapped signal arrives.
# Either of them exiting takes the Pod down and Kubernetes restarts it; there
# is deliberately no restart policy or intentional-versus-unexpected
# distinction here.
wait -n || true
stop
wait "$c" "$b" 2>/dev/null || true
