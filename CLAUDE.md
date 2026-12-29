# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Self-hosted semantic memory. Written in Go as a single static binary.

Stack:
- **Qdrant** — vector database for storing embeddings (shared `infra-qdrant` in production)
- **text-embeddings-inference (TEI)** — local embedding model server
- **Traefik v3** — reverse proxy with Let's Encrypt SSL
- **mcp-go + Chi** — Go HTTP server and MCP implementation

## Architecture

Two Docker services in this repo: `memory-embeddings` (TEI), `memory-mcp` (Go server). Qdrant is provided by the infra stack (`infra-qdrant`) and reached on the `infra` Docker network. TEI and Qdrant are internal — not exposed outside Docker networks.

```
Client → Traefik (mcp.<domain>) → memory-mcp:8000 (Go)
           ├─ /memory   → memory MCP (X-API-Key)
           │             (tools include RAG when ENABLE_RAG=true)
           ├─ /viz/     → viz dashboard (Authentik + proxy secret, ENABLE_VIZ)
           ├─ /health   → liveness (no auth)
           └─ /ready    → Qdrant + embedding readiness (no auth, not routed by Traefik)
```

Single Go process serves all routes on one port via Chi router. `/memory` accepts API-key and optional OAuth auth. `/viz` combines Traefik Authentik ForwardAuth with an application-verified proxy secret so browsers get OIDC without trusting identity headers directly.

Viz and RAG are toggled by `ENABLE_VIZ` / `ENABLE_RAG` env vars. Disabled features do not require their secrets or register their routes. Viz requires Traefik to overwrite `X-Personal-Memory-Proxy-Secret` with `VIZ_PROXY_SECRET` after successful ForwardAuth. Backup runs as a goroutine.

### Qdrant collections

| Collection | Purpose |
|---|---|
| `memory` | facts written via `store_fact` (default memory layer) |
| `doc_chunks` | markdown chunks from `RAG_DOCUMENTS_DIR` (when `ENABLE_RAG=true`) |
| `doc_folders` | folder summaries for hierarchical search (when `ENABLE_RAG=true`) |

Collection name is now a `qdrant.Client` field, not a constant — one client per collection.

## Project Layout

```
cmd/
  server/main.go           — entrypoint, Chi router, graceful shutdown
  indexer/main.go          — standalone RAG indexer binary (cron-friendly)
  memory-integration/      — versioned client bundle install/update/verify/rollback/render and artifact-conformance adapter
  maintenance/             — manifest-bound lifecycle maintenance analyzer/actions
  migrate-memory-lifecycle/ — dry-run/apply/rollback lifecycle migration
internal/
  config/                  — env vars → struct
  middleware/auth.go       — X-API-Key + Bearer auth
  qdrant/client.go         — Qdrant REST client (upsert, search, scroll, delete, snapshots, field index)
  embeddings/client.go     — TEI REST client (Embed + EmbedBatch, batch size 32)
  memory/
    server.go              — memory MCP tools
    cache.go               — in-memory cache with TTL + invalidation
    lifecycle/             — normalized lifecycle model, validation, authority ranking
    lifecycle_adapter.go   — memory read-path filters, formatting, and lifecycle counts
  lifecyclemigration/      — immutable manifest, safe resume, and compare-before-rollback
  rag/
    chunker.go             — markdown-aware chunking (heading → paragraph → sentence)
    summarizer.go          — folder summaries (filenames + first H1/H2/H3)
    indexer.go             — walk + incremental upsert, stale cleanup, batched embeds
    server.go              — MCP tools: search_documents, reindex_documents
  viz/
    handler.go             — Chi subrouter: /{tab}, /api/facts, /api/graph, /api/duplicates, /api/documents, /assets/*
    similarity.go          — cosine similarity
    static/                — embedded dashboard: shell.html + views/*.html + assets/{styles.css, js/*.js}
  backup/loop.go           — snapshot + prune goroutine
integrationbundle/         — embedded manifest/policy/templates, validated rendering, discovery, transactional client installation
```

## MCP Tools

### Writing
- `store_fact(fact, tags?, primary_tag?, namespace?, permanent?, valid_until?, temporary?, replaces?, lifecycle_state?, ...)` — embed and save a fact; `replaces` retires the listed current facts; optional lifecycle inputs create a validated explicit target
- `update_fact(old_query, new_fact, valid_until?, lifecycle_state?, ...)` — find by similarity or exact ID, replace text, and preserve or explicitly replace lifecycle metadata; an empty `valid_until` removes the expiry date
- `set_fact_lifecycle(point_id, lifecycle_state, ...)` — replace validated lifecycle metadata by exact ID without re-embedding
- `verify_fact(point_id)` — record that a valid, unexpired current fact was checked; changes only `verified_at`
- `replace_facts(new_point_id, old_point_ids)` — mark current facts as superseded by a stored current fact, with links on both sides
- `delete_fact(query, namespace?)` — find by similarity and delete
- `forget_old(days?, namespace?, dry_run?)` — deprecated content-free maintenance preview; direct deletion is refused
- `import_facts(facts)` — bulk import from JSON string

### Reading
- `recall_facts(query, tags?, namespace?, limit?, lifecycle_mode?, as_of?)` — lifecycle-ranked semantic search; defaults to valid, non-expired current facts, supports `current`/`history`/`as_of`/`include_all`, and async-increments `recall_count`
- `list_facts(tags?, namespace?)` — list all facts with metadata
- `find_related(query, namespace?, limit?)` — lifecycle-ranked related facts with cosine scores; valid superseded facts remain eligible above the duplicate threshold
- `review_memory(kind?, namespace?, days?, min_similarity?, limit?, offset?)` — read-only cleanup candidates among valid current facts: `similar` pairs, `expired`, `unverified`, `unused`, `ungrouped`; without `kind` returns counts
- `get_stats()` — counts, namespace/tag breakdown, most recalled
- `list_tags(namespace?)` — all tags with counts
- `export_facts(namespace?)` — export as JSON

### RAG (when `ENABLE_RAG=true`, registered on the `/memory` MCP endpoint)
- `search_documents(query, limit?, mode?)` — hierarchical search by default: top folders first, then chunks inside those folders, with flat fallback. `mode="flat"` forces a single-collection vector search. `mode="hybrid"` fuses vector and BM25 word rankings and works only when the RAG binding sets `search_mode: "hybrid"`; the configured mode applies when `mode` is omitted.
- `reindex_documents()` — launches incremental re-indexing in a background goroutine. Skips unchanged files (SHA256 hash). Mutex-guarded — only one reindex at a time. Stale-file cleanup is aborted if the walk was incomplete or would remove >50% of the index.

## Data Model (Qdrant payload)

```
text              string    — the fact
namespace         string    — logical group (default: "default")
tags              []string  — labels
permanent         bool      — never deleted by forget_old
valid_until       string    — ISO date; expired facts excluded from search
created_at        string    — ISO datetime
updated_at        string    — ISO datetime (set on update)
recall_count      int       — times returned by recall_facts
last_recalled_at  string    — ISO datetime
user              string    — from MEMORY_USER env var
lifecycle_state   string    — current, historical, superseded, or disputed; no lifecycle fields means legacy current
canonical         bool      — explicit current-only authority hint; not globally unique
provenance        object    — origin source and optional reference; not a trust score
verified_at       string    — optional RFC3339 verification timestamp
lifecycle_transitioned_at string — server-recorded RFC3339 time of the latest lifecycle-state transition
supersedes        []string  — normalized IDs replaced by this fact
superseded_by     []string  — normalized IDs replacing this fact; required for superseded state
```

The normative lifecycle contract, including visibility and rollout behavior, is in `website/src/content/docs/lifecycle/fact-lifecycle-contract.md`.

### Point IDs

- **New points**: deterministic UUID-v5-like hex derived from namespace + exact text
- **Legacy points**: numeric and text-only deterministic IDs; both remain readable and can be rewritten with `cmd/migrate-memory-ids`

The Qdrant client unmarshals `id` into `interface{}` and converts to string with `parsePointID`. Don't assume IDs are always strings — Qdrant returns whatever was stored.

## Environment Variables

| Variable | Default | Description |
|---|---|---|
| `API_KEY` | — | Shared secret for `X-API-Key`. Required unless OAuth secures `/memory`. Empty auth fails startup by default. |
| `ALLOW_INSECURE_AUTH` | `false` | Explicit isolated-development escape hatch for running without API-key/OAuth auth (and viz without a proxy secret). Never enable in production. |
| `MEMORY_USER` | `claude` | Username stored in fact metadata |
| `MEMORY_DOMAIN` | required | Domain — MCP at `mcp.<domain>` (used by Traefik labels in deploy) |
| `QDRANT_URL` | `http://memory-qdrant:6333` | Qdrant endpoint. In production: `http://infra-qdrant:6333` |
| `QDRANT_API_KEY_FILE` | none | Absolute path to a file holding the Qdrant service API key (sent as `api-key`). Preferred over `QDRANT_API_KEY`; set at most one. Unset means no Qdrant auth. An unreadable or malformed key fails startup. |
| `QDRANT_API_KEY` | none | Qdrant service API key as a value; use only where a secret file is impractical. |
| `EMBED_URL` | `http://memory-embeddings:80` | TEI endpoint |
| `EMBED_MODEL` | `intfloat/multilingual-e5-small` | Expected TEI model ID |
| `EMBED_MODEL_REVISION` | pinned commit | Immutable 40-character model commit |
| `ADOPT_EXISTING_EMBEDDING_IDENTITY` | `false` | One-start binding for verified legacy collections without identity metadata; never overrides mismatch |
| `ENABLE_VIZ` | `false` | Enable visualization dashboard |
| `VIZ_PROXY_SECRET` | — | Required only when `ENABLE_VIZ=true`; Traefik overwrites the trusted proxy header after ForwardAuth. |
| `CACHE_TTL` | `60` | Search cache TTL in seconds |
| `VERIFY_AFTER_DAYS` | — | `namespace=days` pairs after which facts need verification, e.g. `work=90,tech=180`; empty disables the marks |
| `VERIFY_PERMANENT_AFTER_DAYS` | — | The same for permanent facts; empty never marks them |
| `TEMPORARY_FACT_DAYS` | `90` | Days until a fact stored with `temporary=true` expires |
| `DEDUP_THRESHOLD` | `0.97` | Cosine similarity for dedup |
| `RELATED_FACT_LOW` | `0.60` | Minimum cosine similarity for related-fact candidates |
| `CONTRADICTION_LOW` | — | Deprecated fallback for `RELATED_FACT_LOW` for one deprecation window; ignored when the new variable is set |
| `KEEP_SNAPSHOTS` | `7` | Snapshots to retain |
| `BACKUP_INTERVAL_HOURS` | `24` | Backup frequency in hours |
| `VIZ_SIMILARITY_THRESHOLD` | `0.65` | Cosine similarity threshold for graph edges |
| `MCP_PORT` | `8000` | HTTP port |
| `ENABLE_RAG` | `false` | Enable document RAG tools (`search_documents`, `reindex_documents`) |
| `RAG_DOCUMENTS_DIR` | `/root/documents/personal` | Root directory to index. Hidden dirs (`.git`, `.sync`) are skipped. |
| `RAG_CHUNK_MAX_BYTES` | `1500` | Max chunk size in bytes (heading → paragraph → sentence → hard split) |
| `RAG_FOLDER_TOP_K` | `3` | Top N folders to consider in hierarchical search |
| `RAG_FOLDER_THRESHOLD` | `0.50` | Min folder similarity score; below this, fall back to flat chunk search |
| `RAG_COLLECTION_CHUNKS` | `doc_chunks` | Qdrant collection for chunks |
| `RAG_COLLECTION_FOLDERS` | `doc_folders` | Qdrant collection for folder summaries |
| `RAG_REINDEX_INTERVAL_MINUTES` | `0` | How often the in-server goroutine auto-re-indexes. 0 disables (run manually or via `cmd/indexer`). |

Never hardcode credentials. Use `.env` file (excluded from git).

## Key Implementation Details

### memory/server.go
- Collection creation and model compatibility are verified by `internal/embeddingidentity` before memory workers start
- `cache.Invalidate()` is called after any write operation (store, delete, update, import, forget_old)
- Recall events, including cache hits, are queued to a bounded worker that batches atomic Qdrant increments and drains during graceful shutdown; metrics remain best-effort under hard kills
- `forget_old` defaults to `dry_run=true` — safe by default
- New point IDs are deterministic from namespace + exact text; legacy numeric/text-only IDs are handled on read and by the standalone migration
- TEI and Qdrant accessed via Docker network (no auth needed)
- Similarity scores are cosine proximity, not contradiction or entailment probability. Duplicate, related, disputed, and superseded are distinct concepts; inspect structured related candidates semantically before acting on them.
- `store_fact` returns `status`, `stored`, optional `point_id`/`duplicate`, `valid_until` for a temporary fact, and `related_facts`; `find_related` returns `count` and `related_facts`. Candidates include text, score, namespace, tags, and normalized lifecycle metadata, with a text fallback for older clients.
- Duplicate prevention is unchanged except that a valid superseded fact does not block a new current fact. Related-fact feedback does not auto-supersede, classify disputes, or invoke an LLM.
- `recall_facts` defaults to valid, non-expired current facts; payloads with no lifecycle fields are legacy current. `history`, `as_of`, and `include_all` expose every valid, non-expired state and mark disputed facts uncertain. `as_of` changes only the expiry reference and does not reconstruct historical intervals. Operational context remains current-only.
- Structured recall results expose `semantic_score`/`semantic_rank`, lifecycle-adjusted `final_rank`, normalized lifecycle, decision, safe reason codes, and `point_id`; the text fallback omits point IDs and lifecycle relationship IDs. Lifecycle ranking uses a bounded semantic candidate pool. A canonical current fact enters the preferred tier, ahead of all ordinary current facts, only when it is in that pool and within `lifecycle.CanonicalPreferenceMargin` (0.02 cosine) of the best current match; otherwise it shares the ordinary tier, which is ordered by similarity. Vector scores never change. Recall cache identity includes lifecycle mode and the applicable `as_of` date.
- Duplicate detection in `store_fact` and `import_facts` also requires equal digit groups in the same order, because embeddings barely separate changed versions, dates, or amounts. Such facts are returned as related instead. Signs and other symbols are not compared. A full first window triggers one wider search (1,000 candidates) before the write is refused as inconclusive.
- `find_related`, `list_facts`, `export_facts`, `get_stats`, and Viz retain history-inspection visibility as defined in `website/src/content/docs/lifecycle/fact-lifecycle-contract.md`; malformed explicit lifecycle metadata remains inspectable but is never current truth.
- `replaces` and `replace_facts` (`internal/memory/replace.go`) are the only writes that create both sides of a relationship. All IDs are validated before the first write; a partial failure keeps the new fact and returns `not_replaced`, safe to retry. `supersedes` alone records only the link.
- Lifecycle writes are explicit and validated. `store_fact`/`update_fact` preserve old-client behavior when lifecycle inputs are omitted; `set_fact_lifecycle` uses exact IDs and a lifecycle-only ordered Qdrant batch without re-embedding.
- Lifecycle migration is standalone, dry-run-first, manifest-backed, and never runs at startup. Apply/rollback require stopped writers; rollback uses compare-before-restore and never overwrites post-migration lifecycle changes.

### memory/review.go
- `review_memory` never writes, embeds, calls a model, or counts recalls. The calling client judges the candidates and applies confirmed changes with the existing tools by `point_id`
- `needs_verification` in recall, the text mark in operational context, and `kind=unverified` in review are computed on read from `VERIFY_AFTER_DAYS` and, for permanent facts, `VERIFY_PERMANENT_AFTER_DAYS` (`internal/memory/verification.go`); they never change rank, visibility, or lifecycle state; Viz marks the same facts through `WithVerificationCheck`
- `similar` compares stored vectors pairwise from the mutation-match threshold upwards. Above 3,000 unexpired facts it refuses instead of returning a partial comparison; counts then report `similar: null`

### contextcatalog/ and memory/project_registration.go
- `ensure_project` is registered only when `MEMORY_AI_CONFIG_FILE` sets `registration.mode=client_declared`. The variable name and the ignored AI fields in that file remain for compatibility; the server runs no generative model
- The catalog journal must keep reading records written by the removed maintenance layer; startup reconciliation depends on it

### memory/lifecycle and lifecycle_adapter.go
- `lifecycle.Parse(payload, pointID)` is the single normalization and validation boundary. Only a payload with no lifecycle fields is treated as legacy current; malformed explicit metadata returns a non-sensitive invalid view and must not panic.
- Lifecycle transitions are explicit, reversible, and idempotent when target invariants pass. `lifecycle_transitioned_at` is server-recorded and preserved across idempotent same-state writes; maintenance retention never substitutes content `updated_at`. `permanent` controls retention protection only, while expired `valid_until` excludes even current facts from current-context flows.
- Ordinary memory reads accept explicit `maintenance_status=active` and legacy missing status. Quarantined or malformed maintenance records are excluded; `cmd/maintenance analyze` is the content-free inspection path. Viz defaults (including graph and duplicates) are also active-only; authenticated operators may explicitly read valid quarantined ordinary fact summaries (including fact text and point ID) plus normalized maintenance metadata through `GET /viz/api/facts?maintenance_status=quarantined`, with no mutation or purge controls. This protected UI/API is not content-free; CLI manifests, journals, and command output are. Explicit manifest-bound `quarantine`/`restore` require stopped writers plus `--confirm-server-stopped`, produce private content-free journals, and use a bounded cleanup context to preserve ambiguous outcomes after cancellation. Manual purge is CLI-only: explicit manifest IDs, a completed minimum quarantine age, `--confirm-purge`, a fresh snapshot identity re-proved before each deletion, and a checksum-bound mode-`0600` archive outside Qdrant's managed snapshot rotation; no scheduler, and any production run is a separate explicitly approved maintenance window after deployment, never this implementation or its tests. No payload-fingerprint CAS exists in Qdrant: an unverifiable concurrent write is ambiguous, not success.

### qdrant/client.go
- Collection name is a struct field — `NewClient(url, collection string)` — one client per collection
- Both `Search` and `Scroll` receive point IDs as `interface{}` and normalize via `parsePointID`
- Scroll uses `interface{}` for offset to handle both string and numeric next_page_offset
- `CreateFieldIndex(field, schema)` creates payload indexes (used by RAG for fast `file_path` / `folder_path` filtering)
- `ReplaceLifecyclePayload` updates only lifecycle keys through an ordered strong batch; it never rewrites vectors or unrelated payload metadata
- Supports snapshot create/list/delete for the backup loop
- Reads and updates Qdrant 1.16+ collection metadata used by the embedding identity guard

### embeddingidentity/identity.go
- Verifies configured model ID/revision against TEI `/info`, including dtype, pooling, and probe vector size
- Preflights every active collection before any metadata write; non-empty legacy collections require one-shot explicit adoption
- Stored mismatches always fail startup and cannot be overridden by the adoption flag

### rag/indexer.go
- Single `ScrollAll` at the start of `Run` snapshots every file's hash + expected chunk count; per-file hash checks are in-memory afterwards (no N+1 round-trips)
- Files are truly "unchanged" only when hash matches AND `actualCount == totalChunks` — a half-indexed file (partial upsert from a prior run) is detected and rebuilt
- Embeds are batched via `embeddings.Client.EmbedBatch` (TEI sub-batches of 32)
- Generation-based replacement writes and verifies a complete new file generation before deleting old chunks; empty files remove their old generations
- Stale cleanup aborts if the walk had any errors OR if it would remove more than half the known files (guards against transient Resilio/FS glitches wiping the index)
- Walk skips hidden dirs (`.git`, `.sync`, `.trash`, …) except for the root

### rag/server.go
- `Server.EnsureIndexes` / package-level `rag.EnsureIndexes` create payload indexes after the shared embedding identity guard has created and verified collections
- `reindex_documents` is mutex-guarded (`sync.Mutex.TryLock`) and runs on the server-lifetime context so graceful shutdown cancels in-flight reindexing
- `rag/hybrid.go`: vector and BM25 lists are fused with RRF (k=2, 100 candidates each); equal texts count once per list and are shown once. Word-only results have a null `score`; `matched_by` names the sources. The word index is created at startup from the RAG binding's optional `word_stemmer`
- RAG binding `merge_short_chunks` joins chunks with fewer than 20 letters/digits outside headings to a neighbour. It changes the chunk layout, so enabling it re-embeds every document
- `search_documents` accepts only `mode=hierarchical|flat|hybrid`, caps integer `limit` at 100, and returns paths relative to `RAG_DOCUMENTS_DIR`

### viz/handler.go
- Chi subrouter with JSON APIs (`/api/facts`, `/api/graph`, `/api/duplicates`, `/api/documents`), asset server (`/assets/*`), and a shell handler for `/` + `/{tab}` — all tab paths return the same HTML (SPA with History API routing on the client)
- `static/` subtree is embedded via `//go:embed all:static`; `shell.html` is composed with view fragments at handler construction time, cached as `composedHTML`
- `WithDocumentRAG(chunks, docsDir)` is an opt-in hook; when nil, `/api/documents` returns 404 and the Documents tab is hidden client-side
- Graph API computes pairwise cosine similarity in-process; caps at `max_edges` strongest edges
- The app verifies `VIZ_PROXY_SECRET`; Traefik must overwrite the trusted header only after Authentik ForwardAuth succeeds

### cmd/server/main.go
- Chi router with logger + recoverer middleware
- Public: `/health` (liveness) and `/ready` (cached dependency readiness), no auth
- `chi.Group` applies API-key/OAuth auth to `/memory`
- `/viz` uses app-level proxy-secret middleware in addition to Traefik/Authentik; `/health` remains public
- `signal.NotifyContext` for graceful shutdown; backup goroutine respects context
- Single `StreamableHTTPServer` per MCP server

## Build & Deploy

### Client integration bundle

- `cmd/memory-integration` manages bundle `0.4.0` for Codex, Claude, ChatGPT, and generic MCP targets; client configuration roots are explicit and never inferred.
- Codex activation merges a managed block into target-root `AGENTS.md` and installs a skill. Claude activation installs rules/skill and merges only its owned hook into `settings.json`. ChatGPT always requires an official UI/admin step.
- `integrationbundle` mutations are supported only on Darwin and Linux, use no-follow root-relative writes, locking, verified state, bounded backups, and compare-before-restore recovery. User override files are never overwritten.
- `conformance-adapter` emits normalized bundle-policy/artifact traces only from canonical enum-only policy recipes, never from suite assertions. Recipes are identity-bound and authorized by referenced rules; selected rendered artifacts must decode to the matching canonical policy/config. It never reads real prompts, tools, credentials, endpoints, or client state, and its reports are not live proprietary-client evidence.
- `make integration-bundle-public` builds the adapter and runs all 32 public scenarios for all four client families without Qdrant, TEI, model downloads, or credentials. Generated output belongs in ignored `integration-results/`.
- Public usage and evidence semantics are documented in `website/src/content/docs/integration-bundle/guide.md`.

### Local build
```bash
make test
```

### Docker (multi-stage)
```bash
docker build -t personal-memory .
```
Builder/runtime base images are digest-pinned. TEI, Qdrant, and the embedding model revision are immutable in repository compose. Browser assets are exact-version downloads checked against `build/browser-assets.sha256` before compilation.

Stable releases attach validated standalone local Compose assets for
`linux/amd64` and `linux/arm64`. The application image is multi-platform. AMD64
uses the reviewed official TEI CPU digest; ARM64 uses
`ghcr.io/dzarlax-ai/personal-memory-tei-arm64`, rebuilt for every release from
the exact upstream commit in `deploy/local/tei-arm64-source.env` and then pinned
by digest. Updating that source commit is an explicit dependency review, never
an automatic `main`/`latest` update.

### CI/CD
`.github/workflows/docker.yml`: on push to `main`, runs the repository gates,
then builds and pushes a multi-platform
`ghcr.io/dzarlax-ai/personal-memory:{latest,sha}` image.

`.github/workflows/release.yml`: on a stable version tag, validates the tree,
rebuilds the multi-platform application and pinned-source ARM64 TEI images,
renders both local Compose assets, produces checksums and provenance, and
creates or updates the matching GitHub Release.

### Deploy
Production deploy configs live in `personal_ai_stack/deploy/memory/`. Deploy skill (`deploy-personal`) handles syncing configs and pulling the latest image on the VPS.
This repository does not update that external deploy config automatically. Production needs a separate reviewed diff for `VIZ_PROXY_SECRET`, the Traefik header overwrite, immutable dependency refs, and a concrete application `sha-*` tag/digest; do not deploy moving `latest`.

## Verification

After setup:
- `curl https://mcp.<domain>/health` → `ok`
- `http://localhost:6333/dashboard` on the VPS shows the `memory` collection
- Legacy data from the Python implementation is read transparently (numeric IDs handled)
