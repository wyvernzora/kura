# AGENTS.md — kura monorepo

The single agent-context file for the whole repo. Read the user-global
rules first (`~/.agents/AGENTS.md`, `~/.agents/go.md`); they apply unless
explicitly contradicted here. Per-service context, learnings, and
overrides live in the service sections below. Paths inside a service
section are relative to that service's directory unless they start with
`services/`.

## Layout

| Path | What it is |
|---|---|
| `cli/` | the `kura` CLI: REST client for the suite services; dev/operator tool, no image |
| `services/library-manager/` | kura core: library manager, REST API (no embedded UI, no MCP — the gateway serves that) |
| `services/release-indexer/` | release indexer with built-in `sources/{dmhy,nyaa}` crawlers |
| `services/gateway/` | suite gateway: Caddy + two MCP servers + SPA, one origin over every service API |
| `integrations/n8n/` | the suite n8n node package: one Kura node (series/release/queue resources) + a queue trigger |
| `prompts/` | reserved: versioned agent/matcher prompts |
| `deploy/` | reserved: deployment manifests |

One `go.work` spans the Go modules. `make check` at the root fans
out to module Makefiles; prefer per-module `make` during iteration.

Tooling config is repo-wide and lives at the root: `.golangci.yml`,
`.gitignore`, `.gitattributes`, `.editorconfig`, `.tool-versions`,
`lefthook.yml`. Do not add per-service copies — prefer unifying
conventions repo-wide in general. Two exceptions: `.dockerignore` stays
per-service (each service is its own docker build context), and
Makefiles stay fully self-contained per service — no shared make
fragments unless the whole Makefile system moves to the root someday.

`scratch/` at the repo root is the gitignored agent scratch directory —
coding-agent context, specs, plans, and local notes. Read it before
starting non-trivial work; update it when context shifts.
`scratch/local.md` holds actual mount paths and machine-specific details;
committed docs use generic public examples (`/media/anime/series`,
`/media/anime/inbox`).

## Commit convention (enforced)

Conventional Commits v1.0.0, subject ≤72 chars, enforced by
`.githooks/check-commit-subject.sh` via lefthook and CI:

- Types: feat, fix, docs, refactor, test, build, ci, chore, perf, revert.
- Scopes (closed enum): `library`, `indexer`, `gateway`, `backup`, `repo`,
  `deps`, `release`, `n8n`, `deploy`, `cli`. Scope says where; type says what
  kind. Adding a scope is a deliberate one-line change to the hook.
- Merge commits and `fixup!`/`squash!` markers are exempt.
- Commit messages must not mention Claude/AI tooling —
  `.githooks/block-ai-brand-commit-msg.sh` rejects them. No
  `Co-authored-by` / "Generated with …" trailers.
- Hooks install via `lefthook install` (root `lefthook.yml`); run once
  per checkout.

## Documentation policy (enforced by review)

- Process documentation never lands in a final commit. No design/RFC
  documents, review ledgers, phase plans, decision logs, checkpoint
  notes, or any other development-process record — polished or not —
  anywhere in the tree. If a document describes how a change came to be
  rather than what the system is, it stays out of the commit.
- Committed documentation is deployment- and operations-focused,
  written as a description of the system as it exists: each service's
  canonical architecture reference (`design.md`), configuration and
  runbooks (`operations.md`), metrics contracts, and spec→test maps.
- Rationale worth keeping is condensed into those docs as brief
  current-state notes (e.g. a short rejected-alternative paragraph in a
  service `design.md`) and into commit messages and PR bodies. Working
  design docs live in `scratch/` (gitignored) while the work is in
  flight and are purged before the final commit.

## Versioning and artifacts

- Repo-wide versioning: one `vX.Y.Z` tag line for the whole monorepo,
  continuing the original kura lineage. The release workflow builds every
  service image at that version.
- Directories and commit scopes are unprefixed. Service images live
  under the registry namespace `ghcr.io/wyvernzora/kura/<component>`
  (`library-manager`, `release-indexer`, `gateway`, `n8n-nodes`). Binaries keep the
  `kura-` prefix (`kura-library-manager`, `kura-release-indexer`) since
  PATH has no namespace. The developer/operator CLI is the exception:
  its binary is plain `kura` and it has no image.
- Separate crawler images are no longer published; DMHY and Nyaa run inside
  `release-indexer`. The n8n nodes ship as one image,
  `ghcr.io/wyvernzora/kura/n8n-nodes`.

## End-to-end tests (all services)

- E2E tests, once authored, are load-bearing regression contracts. ANY
  change to an existing e2e scenario — whether the work is related or
  unrelated, whether the change is one assertion or a rewrite, whether or
  not a feature change "requires" the update — requires explicit user
  approval before the edit. The agent must surface the proposed change
  with a detailed explanation of (a) what behavior the scenario currently
  asserts, (b) what is changing in the scenario, and (c) why the system
  change demands the scenario change rather than a system fix. No
  exceptions. If a scenario fails because the system under test changed,
  surface the failure for review; do not mutate the assertions to turn
  red into green. The library e2e suite lives at `cli/e2e`: CLI-driven
  txtar scenarios against the stub library-manager server. The same rule covers the releases
  conformance/smoke suites.
- When the user explicitly reports that the app is not behaving as
  required (a bug report, "this is wrong," "shouldn't do X"), add an e2e
  regression scenario alongside the fix when feasible. The scenario
  reproduces the reported behavior in its red state and asserts the
  corrected behavior in its green state. Skip only when the bug genuinely
  cannot be exercised through the e2e harness; surface that limitation in
  the response so the user can decide whether to add coverage some other
  way.

---

## services/library-manager — kura core

### About Kura

- **Name:** Kura.
- **Domain:** anime-first library manager, broadly similar in category to Sonarr.
- **Priority:** anime behavior comes first; other series types can work when compatible but should not drive the design.
- **Product shape:** no bloat. Prefer CLI tools for manual use and the gateway's MCP tools for agentic use.
- **Operational scale:** personal anime library automation, not a high-throughput multi-writer file transaction system. Expect new episodes a few times a week and occasional season upgrades, usually flowing qbit/download inbox -> Kura -> library with an LLM agent driving Kura. Kura is the only intended writer inside the library root; other tools should be readonly there, and direct human writes are rare. Avoid engineering for AWS-S3-scale concurrency or hostile library writers unless the product requirements explicitly change.
- **UI:** none embedded — the suite web UI lives in `services/gateway/web` (SPA served by the gateway, which proxies this service's REST API). The configured REST transport serves the API only.
- **Distribution:** Go application shipped as a Docker container.

### Stack

- **Language:** Go (1.26.3 or newer; the codebase uses the generic `errors.AsType` from the 1.26 stdlib). Pinned in `go.mod`, `.tool-versions`, and `Dockerfile`.
- **Main command entrypoint:** `cmd/kura-library-manager` — a serve-only
  flag-driven binary. `-config` defaults to `/etc/kura/library-manager.toml`;
  `-version` prints the build version.
- **Workflow facade:** `internal/workflow` exposes Add/Import/Show/List/Stage/Scan/Reset/Trash/Reindex/Remove + Reconcile{Plan,Apply,Recover}. The Go API behind the REST transport.
- **Reconcile internals:** `internal/reconcile` builds plans, applies them, and recovers stuck claims. Imported only via the workflow shim.
- **Scan internals:** `internal/scan` walks a series directory, parses filenames, and reconciles findings against persisted state. Imported only via the workflow shim.
- **Resolution:** `internal/resolve` matches user-supplied selectors to a series ref via registered strategies (text, `tvdb:<id>`, `dir:`, etc.).
- **Storage primitives:** `internal/storage/{indexfile,seriesfile,planfile,paths,seriesdir,trashfile}` own the on-disk JSON / JSONL formats and CAS write semantics. One package per file kind. Sibling storage packages do not import each other; `paths` is the leaf.
- **Coordination:** `internal/coord` provides per-series and per-index ctx-cancellable serialization plus CAS retry. Owns `Holder` and `Mutator` types.
- **Jobs:** `internal/jobs` runs async workflow ops and exposes a registry for polling-based clients.
- **Provider:** `internal/provider` is the metadata-provider abstraction; `internal/provider/tvdb` is the only implementation today.
- **Domain types:** `internal/domain/{refs,media,series,filename,selector}` are pure types shared across packages. Leaf-level — they do not import sibling internal packages.
- **Inbox:** `internal/inbox` walks the configured `library.inbox` tree on demand (NFC-normalized entries; dotfiles and download-in-flight markers like `.partial`/`.!qB` hidden by default). Selector primitives live in `internal/domain/selector`.
- **Search keys:** `internal/searchkey` computes the per-series fuzzy-search blob shipped on `ListRow` — flattened, deduplicated alias lines fed to client-side fuse.js. Never user-facing.
- **Transports:** `kura-library-manager --config=...` hosts `internal/server/rest` (REST API under `/api/*`, unauthenticated — the deployment's fronting proxy is the only gate). REST is the only transport: the suite MCP surface belongs to `services/gateway`. Servers depend on `internal/workflow` for behavior. The CLI lives in `/cli`; binary `kura` is a pure REST client discovered through `KURA_SERVER_URL` (default `http://127.0.0.1:8080`).
- **Cross-cutting:** `internal/progress` (ctx-routed reporter), `internal/textnorm` (NFC), `internal/fsop` (atomic filesystem moves), `internal/mediainfo` (mediainfo binding), `internal/config` (strict TOML loading, defaults, validation, metadata-source construction), `internal/errkind` (typed error categorization), `internal/sweep` (periodic background work), `internal/metrics` (Prometheus registry, `kura_library_*`; exposed on the `server.metrics` listener, default `:9090` — see `docs/metrics.md`), `pkg/api` (wire response shapes plus public `refs`, `selector`, and `media` vocabulary facades).
- **Container:** Docker, single-binary image.

### Commands

```sh
go run ./cmd/kura-library-manager --config=/tmp/library-manager.toml
go test ./...              # full service test suite
go build -o bin/kura-library-manager ./cmd/kura-library-manager
make check                 # lint + vet + tests (preferred verification)
docker build -t kura-library-manager .
docker run --rm kura-library-manager
```

Prefer single-package or single-test runs during iteration (`go test ./internal/workflow/...`, `go test -run TestX ./...`). Full suite is for the final verification pass.

### Library layout (on disk)

- Kura targets existing Plex-style anime series libraries and preserves their structure during bootstrap.
- Library index: `<library>/.kura/index.jsonl` (never inside a series directory).
- Per-series Kura metadata: `<series>/.kura/series.json` (never bare `.series.json`).
- Staged external media entries live inside `series.json` episode records, not in `staged.json`.
- Trash metadata lives beside trashed media at `<series>/.kura/trash/<trash_id>/meta.json`, not in `trash.json`.
- Active tracked media must not live under `.kura/`. Kura-managed trash media is the explicit exception.
- Regular seasons: `Season <N>/`.
- Season 0 specials are treated as root-level series files in the target layout. Legacy `Season 0/` folders may exist and must be tolerated during bootstrap.
- BD/DVD extras: `Season <N>/Extra/`, no required internal structure. Scan reports these as skipped and does not manage their contents.
- Target episode naming: `<title> - S02E03 (WebRip 1080p).mkv`.
- Generated filenames use the current series directory name as `<title>`. `series.json` does not store a `filesystemTitle`.
- Resolution shorthand when possible (`4K`, `1440p`, `1080p`, `720p`, `480p`); raw resolution is the fallback.
- Source stays in generated filenames (mediainfo cannot reconstruct it). Codec is intentionally omitted from generated filenames right now.

### Repo conventions

- All Kura-generated JSON files include top-level `schemaVersion`. Initial version is `1`.
- Series metadata uses a single source-neutral `metadataRef`. Do not add local series IDs, `providerRefs`, or `preferredProvider`.
- Keep dependencies intentional and minimal.
- Prefer clear CLI/REST surfaces over background magic.
- Preserve a small, automation-friendly core before adding optional layers.
- `KURA_TVDB_KEY` is the TVDB API environment variable currently used by the code.
- `library.root` in the strict TOML config scopes series selectors. Metadata-ref selectors use `<library>/.kura/index.jsonl`; run `kura reindex` to rebuild it from per-series metadata. `KURA_LIBRARY_ROOT` remains only for the local `path` CLI command.
- `library.inbox` is the download-inbox root that `inbox:<rel>` selectors resolve against. Required at `kura-library-manager` startup (must exist, be a directory, and be disjoint from the library root); CLI verbs reach the inbox only through the server's REST surface.
- `KURA_HOST_ID` overrides `os.Hostname()` for the identity Kura stamps into claim holders and CAS mutators. Set this in container deployments to a stable value (e.g. the underlying host's actual hostname) so a previous container's stuck claim is detected as same-host on restart and can be auto-broken; without it, every container restart mid-apply requires a manual `kura reconcile recover`.
- `library.airing_tail_days` controls how many days after a cour's last episode airs it still counts as airing. Default `7`; `0` disables the tail.
- `sweep.log_retention_days` sets how long the periodic sweep retains forensic JSONL logs — reconcile plan logs at `<series>/.kura/reconcile/*.jsonl` and per-job history logs at `<library>/.kura/jobs/<ulid>.jsonl`. Default `7`.

### Current workflows

- `kura scan <series>` — scan a tracked series directory, record recognized episode media into `series.json`, refresh changed facts for same-path episodes, keep empty spine episodes, and report skipped files/directories.
- `kura scan --replace <series>` — required when a discovered file replaces an existing active season/episode at a different media path.
- `kura stage episode <selector terms> <SxxEyy> <inbox:media-selector>` (plus `stage trash`, `stage extra`) — record an explicit external media file inside the target episode's `series.json` staged record. Media is an `inbox:<rel>` selector under the configured inbox root (or `series:<rel>` for in-place metadata override); absolute paths are not accepted. Active or staged season/episode collisions require `--replace`.
- `kura reconcile plan <series>` — resolve the series selector through the library index, write a JSONL plan under `<series>/.kura/reconcile/<token>.jsonl`, and print the token. Token = snapshot hash; apply re-validates the snapshot at execute time. Empty plans write no plan file.
- `kura reconcile apply <series> <token>` — apply a saved reconcile plan, move staged files into the active layout, move replaced active files under `.kura/trash/<trash_id>/`, write per-trash `meta.json`, append move/result records to the plan JSONL file, and update `series.json`. Does not rename the series root; uses the current directory name for generated media filenames.
- If scan or reconcile plan has no changes, the CLI must not ask to apply anything.
- Kura does not auto-scan or auto-import the inbox. `kura inbox list [path]` lists entries under the configured inbox root on demand (recursive up to depth 5, kind/glob filters, hidden files omitted unless `--all`; accepts an exact file path); `kura stage` consumes `inbox:<rel>` selectors from it.

### Forbidden

- Active tracked media under `.kura/` (only Kura-managed trash is allowed there).
- Bare `.series.json` outside `.kura/`.
- Adding `providerRefs`, local series IDs, or `preferredProvider` to series metadata.
- Background magic in lieu of explicit CLI/REST surfaces.

### Learnings

**Accumulated corrections. This section is for the agent to maintain, not just the human.**

When the user corrects your approach, append a one-line rule here before ending the session. Write it concretely ("Always use X for Y"), never abstractly ("be careful with Y"). If an existing line already covers the correction, tighten it instead of adding a new one. Remove lines when the underlying issue goes away (model upgrades, refactors, process changes).

- For `kura import`, prepend dirname only for empty/text extra terms, preserve `tvdb:<id>` as authoritative, pass mixed text/`tvdb:` terms to the resolver, and treat `dir:` terms as text unless a strategy claims that prefix.
- Attach CLI progress reporting through `context.Context` using `internal/progress` so nested workflows like implicit `reindex` can report.
- Organize commits as appropriate for the work; split unrelated or review-distinct changes into separate commits.
- Keep selector `Term` string-like; strategies own any prefix or shape parsing they need. In resolver strategy matching, treat prefixed terms as text unless a registered strategy claims the prefix; authoritative strategies like metadata ID stop later strategy matching.
- Persist series-level `preferredTitle` and `canonicalTitle` in `series.json`; keep episode-level provider data limited to slot identity and air date.
- For download release triage, prefer staging candidate files with Kura and using the staging report for media facts; reset staged records when the release is not recommended.
- For series-level actions that need review before mutation, use explicit selector-based `plan` and `apply <selector> <token>` workflows instead of combined dry-run/yes commands.
- Top-level `internal` packages must not import child packages of sibling top-level packages; import the sibling facade instead, while child packages may import siblings under their own top-level package.
- When extracting an implementation subpackage, move the full cohesive workflow or leave it in place; do not leave runner/helper remnants in the facade package unless they are intentional public API.
- Workflow responses must never carry raw filesystem paths. Every path field is a scheme-tagged selector: `series:<rel>` for files inside a series root, `inbox:<rel>` for files under the inbox root, `library:<rel>` for paths under the configured library root (e.g. `Show.Root` emits as `library:<series-dir>`). Use the `seriesSelector` / `inboxSelector` / `librarySelector` helpers in `internal/workflow/paths.go` at the response-construction boundary; they panic on outside-root paths so contract violations fail loudly. CLI table renderers strip the prefix for human display via `stripPathScheme`; JSON and REST keep the prefix.
- Treat Kura's library as a single-writer personal anime library on low-IOPS storage, often NFS-backed; do not add high-throughput, multi-writer, or cloud-object-store durability machinery unless a real Kura workflow requires it.
- Thread deploy-time row-building policy from `cmd/kura-library-manager` through workflow/index builders; do not read env vars directly from storage packages.
- Kura does not guarantee forward compatibility for old binaries reading newer on-disk metadata; prefer a clear current-schema contract over version machinery whose only benefit is rollback ergonomics.
- Use namespaced workflow-tag conventions in the UI and integration guidance: `priority:high`, `priority:low`, `maintenance:requested`, and `maintenance:disabled`.
- Commit subjects use Conventional Commits with the closed scope enum above; the former `<scope>: <message>` convention is retired (2026-07, monorepo migration).
- Run LTO/LTFS tooling on a dedicated VM with its own read-only library-root mount and VM-local disposable tape state; derive hot/cold placement from payload-change history rather than raw metadata-write frequency.
- Treat LTO as operator-assisted homelab archival for valuable-but-replaceable data; prefer visible manual recovery conflicts and operator-approved risk over high-availability protocols or automatic conflict resolution.
- Keep library-manager serve settings in strict TOML; reserve environment variables for the TVDB secret, stable host identity, client discovery, and the local `path` command.
- For deployment-shaped E2E, reproduce known load-bearing topology including client placement, Service DNS and HTTP Host through proxy hops, TLS/auth boundaries, and network reachability; production containers reached through host loopback are not cluster-network proof.

---

## cli — the kura CLI

- **Module:** `github.com/wyvernzora/kura/cli`.
- **Binary:** `kura`, built from `cmd/kura`; it is a developer/operator
  tool and does not ship as a container image.
- **Boundary:** REST-client-only. Code under `cli/` must never import any
  service's `internal`; shared wire and vocabulary types come only from the
  services' public packages (`services/library-manager/pkg/api*`,
  `services/release-indexer/pkg/api`).
- **Discovery:** `KURA_SERVER_URL` selects the library-manager REST
  endpoint (default `http://127.0.0.1:8080`). Kura does not authenticate;
  `KURA_TOKEN` is still sent as a bearer header for whatever proxy fronts
  the deployment. `KURA_LIBRARY_ROOT` is used only by the local `kura path`
  command.
- **E2E:** `cli/e2e` owns the CLI-driven txtar scenarios. Its harness
  builds the library-manager stub server with `-tags=e2e_stub` and the
  `kura` CLI as separate binaries.
- **Commands:** `make check`, `make e2e`, `make build`, and `make install`
  from `cli/`.
- **Releases:** `kura crawl <source> <lookback>` automatically threads
  bounded cursor chunks through `POST /api/releases/v1/sources/{source}/crawl` until
  the lookback boundary or archive floor; `--cursor` resumes from a printed
  checkpoint. It needs `KURA_SERVER_URL`
  pointing at the suite gateway (one origin over every service API) or at
  the indexer directly; against a bare library-manager they 404.

---

## services/release-indexer — release indexer

**The canonical reference is [`services/release-indexer/docs/design.md`](services/release-indexer/docs/design.md)** —
the load-bearing design (identity model, data model, queue semantics,
external contracts, seams). Its §2 invariants are settled; do not
relitigate them. For deployment and ops see
[`services/release-indexer/docs/operations.md`](services/release-indexer/docs/operations.md);
for the spec→test map see
[`services/release-indexer/docs/conformance-matrix.md`](services/release-indexer/docs/conformance-matrix.md).
Read design.md before any sizable change.

### About the release indexer

- **Name:** release-indexer (binary `kura-release-indexer`; was the standalone takuhai repo, 宅配 — "home delivery / courier").
- **Domain:** anime **release index** — a durable store + source crawler + work queue
  + query API. It records what an external matching agent reports; it holds no
  matching policy.
- **Crawling is in-process.** One scheduled loop per enabled source crawls the newest
  bounded window and ingests it directly. There is no durable cursor, bootstrap, or
  overlap state. `POST /api/releases/v1/ingest` remains an external-producer
  escape hatch.
- **Surfaces:**
  - Release REST (n8n-driven), under `/api/releases/v1`: `GET /` (list),
    `POST /ingest`, `POST /queue/claim`, `GET /queue/stats`,
    `POST /queue/submit`, `GET /{infohash}`, and `GET /{infohash}/magnet`.
  - Source REST: `POST /api/releases/v1/sources/{source}/crawl` consumes one
    count-and-cursor chunk and ingests it directly; the caller owns the cursor.
  - `/healthz` — a live DB ping.
- **Transport:** HTTP (configured by TOML).
- **Distribution:** one Go binary + Docker container.

### Invariants (do not violate — see design.md §2)

- The indexer is the store; the matcher is the brain. No thresholds/heuristics in the
  indexer.
- A release *is* its infohash (canonical = 40-hex v1 btih; base32 decoded first; pure
  v2 skipped).
- Raw is immutable and kept forever; the match is a derived, recomputable layer.
- Canonical refs are **opaque** strings — shape-validated only, never checked against
  TVDB/kura. The indexer never calls kura.
- Everything is idempotent: re-ingest, re-claim after a crash, re-submit must all be
  safe (a disposition fences on `claim_token`).
- Sources are pluggable: a new source is a new crawler speaking the same `RawPost`
  shape — it must not touch the indexer's core.
- Source failures are observable but do not fail `/healthz`, which remains a DB ping.
- Each source has one sequential scheduled loop; runs never overlap and each run is
  bounded by its configured timeout.

### Stack

- **Language:** Go 1.26.3+ (pinned in `go.mod` / `.tool-versions`). One Go module
  contains the service and both source packages.
- **Entry point:** `cmd/kura-release-indexer/main.go` — strict TOML config selected by
  `--config`; `KURA_RELEASES_DATABASE_URL` is the only normal environment setting.
  Runs migrations, binds HTTP, then starts enabled source loops.
- **Store:** PostgreSQL via `pgx`. Migrations are **embedded goose** in
  `db/migrations/`, run at startup under an advisory lock.
- **Logs:** structured `slog` (JSON) to stderr.

### Package map

```
cmd/kura-release-indexer/   config + wiring + lifecycle (migrate → bind → crawl/serve → drain)
pkg/api/             public wire contract: RawPost, IngestSummary, queue + release
                     DTOs, error envelope, source registry (a leaf)
internal/config/     strict TOML loading, defaults, and validation
internal/crawlrunner/ one non-overlapping scheduled loop per enabled source
internal/ingest/     transport-neutral RawPost normalization + persistence
internal/infohash/   NormalizeInfohash + ErrSkipInfohash — the dedup key
internal/cursor/     list_releases cursor encode/decode + ref/path binding + ref validation
internal/dispatch/   transport-neutral worker/consumer dispatch + sentinel→code helper
internal/rest/       REST handlers under /api/releases/v1
internal/store/      Store interface + param/result types + sentinel errors
internal/store/postgres/  pgx implementation (only backend in v1)
internal/health/     /healthz: DB ping via the Ping seam
db/migrations/       embedded goose SQL migrations
sources/dmhy/        DMHY parser and crawler
sources/nyaa/        Nyaa parser and crawler
```

`store` is a leaf (imports neither `pkg/api` nor the REST layer); REST reaches store
through `dispatch` for the queue/submit routes; REST and scheduled
sources share `internal/ingest`; source packages emit `RawPost` and do not import
storage.

### Commands

```sh
make check                     # fmt + vet + lint + test + build
go test -race -tags=conformance ./...   # conformance suite (real PG via testcontainers)
make smoke                     # real-binary smoke (go test -tags=smoke ./cmd/kura-release-indexer)
```

### Learnings

**Accumulated corrections. This section is for the agent to maintain.** When the user
corrects your approach, append a one-line, concrete rule here before ending the session.

- The conformance suite drives in-process seams (`httptest`, direct dispatch) and **never
  boots the binary**, so deploy-shape bugs — listener wiring, startup migrations,
  fail-fast bind, the graceful-drain order — are invisible to it. Validate the binary
  end-to-end with the real-binary smoke (`make smoke`), not the conformance gate alone.
- `attempt_count` means failed unmatched submissions, not claims; claim crashes must
  not affect matching semantics.
- Keep every source `category` as a TOML string; DMHY maps that string to its existing
  `sort_id` semantics internally.
- Prefer a stateless time-bounded loop plus operator-scripted CLI/ingest primitives
  over durable crawl bookkeeping (cursor/journal/queue): the owner rejected fully
  designed coverage-journal and interval-queue approaches because durable progress
  state can lie and defending it dominates design cost (2026-07).

---

## services/gateway — suite gateway

One origin for the whole suite: Caddy fronting the SPA, the leaf REST
APIs, and two MCP servers. `web/` holds the SPA (React + Vite), `mcp/` the
Python MCP server; the Caddyfile, the Go MCP bridge, and the image live at
the top of the directory. Leaf
addresses come from `KURA_LIBRARY_UPSTREAM` and `KURA_RELEASES_UPSTREAM`,
declared once on the Pod and read by both Caddy and the bridge.
Observability: Caddy writes JSON access logs to stderr (credential
headers scrubbed) and exposes `caddy_http_*` metrics on `:9090`; the
bridge's `internal/metrics` exposes `kura_mcp_*` per-tool metrics on
`server.metrics_address` (default `:9091` — Caddy owns `:9090` in-Pod). See
`services/gateway/web/README.md` for the SPA's structure and commands
(`make check` = lint + typecheck + test + build).

Two MCP endpoints offer tools with the same names, as Streamable HTTP. Some
arguments differ: `list_inbox` takes `nameGlob` and `includeHidden` in v1,
`name_glob` and `include_hidden` in v2, and v2 takes some lists as one string:
status, source and resolution with commas, `tags` of `list_series` with spaces.

- `/mcp/v1` is the Go bridge (`cmd/kura-mcp-bridge`, `internal/mcp`), with
  hand-written tools and sessions. It is configured by `gateway.toml`.
- `/mcp/v2` is `mcp/server.py`: FastMCP turns the OpenAPI contracts that
  both services serve into tools, without sessions. The code names no tool,
  field or path of Kura. Change a tool in the contract YAML of its service.
  `mcp/apis.toml` lists the contracts and is part of the image.
  - It serves once it has both contracts, and reads them again every 30
    seconds. The last good one stays if the new one cannot be fetched or
    parsed, but not if FastMCP can read only a part of it, which it logs.
  - It calls the services through the gateway's own listener. An argument
    that the contract does not list is refused before any call.
  - A GET answer over 128 KiB of JSON is marked and loses its largest top-level
    values, to be requested again narrowed. `get_job` cannot be narrowed, but
    keeps `jobId` and `state`. Errors have the same bound, other answers none.
  - It logs one line for each call to stderr (`component` is `mcp-v2`) and
    has no metrics.
  - If it exits, `entrypoint.sh` starts it again after 5 seconds. Caddy, the
    bridge and `/healthz` do not depend on it. Its data segment is limited to
    160 MiB, so that one huge answer fails. The process uses more in total,
    and the limit does not protect the container's memory as a whole.

`make check` needs `uv` (version in `.tool-versions`) for the Python part;
`make mcp-check` runs that part alone. Python packages come from
`mcp/uv.lock`, only as wheels; after a change in `mcp/pyproject.toml` run
`uv lock` there.

- `web/src/api/gen` is generated by `make gen-types` in `web` from the
  OpenAPI contracts of both services. Never hand-edit it; regenerate and
  commit the result.
