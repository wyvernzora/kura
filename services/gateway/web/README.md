# kura gateway — web UI

The kura suite's web UI: a static SPA built here and served by the
gateway's Caddy, which also reverse-proxies `/api/*`, `/mcp/v1` and
`/mcp/v2` — one origin for the browser, no CORS.

This directory is the SPA only. The Caddyfile, the MCP servers, and the
image that carries them all live one level up in `services/gateway`.

- Build: `make build` (Vite). Dev: `make dev`.
- Image: `kura-gateway`, built from `services/gateway`.
- Upstreams via env, set on the gateway Pod: `KURA_LIBRARY_UPSTREAM` and
  `KURA_RELEASES_UPSTREAM`.
- `src/api/gen` holds the wire types of both services, generated from their
  OpenAPI contracts (`make gen-types`, needs Go); CI enforces drift.

The SPA covers the library. The Releases page remains available in
Storybook only. The gateway still serves the release indexer API.
