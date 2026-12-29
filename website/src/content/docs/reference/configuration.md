---
title: Configuration
---

Use `.env` (not source control) for deployment values. Required values are enforced at startup unless a feature is disabled or its documented alternative applies.

## Server, auth, and dependencies

| Variable | Default | Requirement / purpose |
| --- | --- | --- |
| `MCP_PORT` | `8000` | HTTP port; integer 1–65535. |
| `MEMORY_DOMAIN` | none | Required by the Compose/Traefik deployment; also supplies OAuth resource defaults. |
| `API_KEY` | none | Required unless generic OAuth is enabled or isolated development enables `ALLOW_INSECURE_AUTH`. Cloudflare Access on `/memory/oauth` does not replace the native endpoint's API key. |
| `ALLOW_INSECURE_AUTH` | `false` | Isolated-development escape hatch for `/memory` without API-key/OAuth auth and for Viz without `VIZ_PROXY_SECRET`. Never enable in staging or production. |
| `QDRANT_URL` | `http://memory-qdrant:6333` | Qdrant base URL. |
| `QDRANT_API_KEY_FILE` | none | Absolute path to a file holding the Qdrant service API key (sent as `api-key`). Preferred over `QDRANT_API_KEY`; set at most one. Unset means no Qdrant auth. An unreadable or malformed key fails startup. |
| `QDRANT_API_KEY` | none | Qdrant service API key as a value; use only where a secret file is impractical. |
| `EMBED_PROFILES_FILE` | none | Opt-in JSON profile/binding file for TEI, llama.cpp, OpenAI, or Google. Set its container path in both server and standalone indexer. |
| `EMBED_URL` | `http://memory-embeddings:80` | TEI base URL. |
| `EMBED_MODEL` | `intfloat/multilingual-e5-small` | Expected TEI model ID for the legacy path. |
| `EMBED_MODEL_REVISION` | `614241f622f53c4eeff9890bdc4f31cfecc418b3` | Required immutable model revision. |
| `EMBED_INPUT_PROFILE` | `legacy-raw-v1` | Legacy TEI path accepts only this profile; opt-in backend profiles select their own input profile. |
| `ADOPT_EXISTING_EMBEDDING_IDENTITY` | `false` | One-shot adoption for verified legacy collections; never overrides a stored mismatch. |

## Embedding backend profiles

When `EMBED_PROFILES_FILE` is absent, legacy TEI configuration and collection
names remain unchanged. With it, `bindings.memory` selects a profile and fact
collection, while `bindings.rag` selects a profile, chunk/folder collections, and
`flat`, `hierarchical`, or `hybrid` search. Only active profiles read keys or probe services.
Cloud credentials are referenced by environment variable name (`api_key_env`),
never embedded in the JSON. Cloud selection sends the selected input to the
provider and requires permission for that data; there is no provider fallback.

Optional document settings in `bindings.rag`:

| Field | Default | Description |
| --- | --- | --- |
| `word_stemmer` | none | Language whose word forms the hybrid word index merges, for example `russian` or `english`. Requires `search_mode: "hybrid"`. |
| `merge_short_chunks` | `false` | Join bare headings, table rules, and one-word replies to the neighbouring fragment. |

Hybrid search needs Qdrant 1.20 or later. The server creates the word index at
startup; it needs no new vectors. `merge_short_chunks` changes how documents are
split, so the next index run embeds **every** document again. With a cloud
profile this sends all document text to the provider. Build a new collection
instead of changing it on a live one.

Nonlegacy memory bindings require explicit `dedup`, `related`, `mutation`, and
`viz` thresholds and a calibration `basis`. The migration command suggests them
with `--mode calibrate`. Nonlegacy hierarchical RAG requires
`folder_threshold`. The binding thresholds override the corresponding legacy
threshold variables. Provider/model/input-profile/dimension changes require
matching new collections and an explicit migration; startup refuses an identity
mismatch. See the [configuration examples and migration procedure](https://github.com/Dzarlax-AI/personal_memory/blob/main/docs/examples/embedding-backends/README.md).

## Memory and backups

| Variable | Default | Purpose |
| --- | --- | --- |
| `MEMORY_USER` | `claude` | Fact metadata user. |
| `CACHE_TTL` | `60` seconds | Recall-cache TTL; must be positive. Fact changes clear the cache; `recall_count` in a cached result can lag by up to the TTL. |
| `DEDUP_THRESHOLD` | `0.97` | Duplicate cosine threshold. A fact with different digits is never a duplicate; a changed sign alone is not detected. |
| `RELATED_FACT_LOW` | `0.60` | Minimum related-fact cosine threshold; less than `DEDUP_THRESHOLD`. |
| `CONTRADICTION_LOW` | none | Deprecated fallback for `RELATED_FACT_LOW`; the new variable wins when both are set. |
| `MUTATION_MATCH_THRESHOLD` | `0.90` | Similarity-based mutation threshold. |
| `VERIFY_AFTER_DAYS` | none | Days after which facts of a namespace need verification, as `namespace=days` pairs separated by commas, for example `work=90,tech=180`. Each value is 1 to 3650. Unlisted namespaces are never marked, and permanent facts have their own setting. |
| `VERIFY_PERMANENT_AFTER_DAYS` | none | The same for permanent facts, for example `tech=180`. Empty never marks them. |
| `TEMPORARY_FACT_DAYS` | `90` | Days until a fact stored with `temporary=true` expires, 1 to 3650. Changing it does not affect stored facts. |
| `BACKUP_INTERVAL_HOURS` | `24` hours | Snapshot interval, counted from the newest existing snapshot; must be positive. |
| `KEEP_SNAPSHOTS` | `7` | Snapshots retained; at least one. |

## Optional features

| Variable | Default | Requirement / purpose |
| --- | --- | --- |
| `MEMORY_AI_CONFIG_FILE` | none | Private JSON configuration for [project registration](../tools/#optional-project-registration). Absent means disabled. The name is historical: settings of the removed server-side AI are accepted and ignored. |
| `ENABLE_VIZ` | `false` | Registers visualization only when true. |
| `VIZ_PROXY_SECRET` | none | Required when Viz is enabled unless isolated development explicitly sets `ALLOW_INSECURE_AUTH=true` and Access Viz is disabled. When Access Viz is enabled, the application requires both this proxy secret and a valid browser Access assertion. |
| `VIZ_SIMILARITY_THRESHOLD` | `0.65` | Visualization graph cosine threshold. |
| `ENABLE_RAG` | `false` | Enables document search and indexing. |
| `RAG_DOCUMENTS_DIR` | `/root/documents/personal` | Readable document root. |
| `RAG_CHUNK_MAX_BYTES` | `1500` | Maximum Markdown/text chunk size. |
| `RAG_FOLDER_TOP_K` | `3` | Folders considered by hierarchical search. |
| `RAG_FOLDER_THRESHOLD` | `0.50` | Minimum folder score before flat fallback. |
| `RAG_COLLECTION_CHUNKS` | `doc_chunks` | Chunk collection. |
| `RAG_COLLECTION_FOLDERS` | `doc_folders` | Folder-summary collection. |
| `RAG_REINDEX_INTERVAL_MINUTES` | `0` | Background re-index interval; zero disables it. |

## OAuth for `/memory`

| Variable | Default | Purpose |
| --- | --- | --- |
| `OAUTH_ENABLED` | `false` | Enables OAuth on `/memory`; additive to API-key clients. |
| `OAUTH_ISSUER` | none | Required HTTPS issuer URL when OAuth is enabled. |
| `OAUTH_ADDITIONAL_ISSUERS` | none | Optional comma-separated exact HTTPS issuer URLs for separately reviewed OAuth clients. Empty entries, duplicates, and the primary issuer are rejected. Each additional issuer uses its own OIDC discovery and JWKS verification. |
| `OAUTH_RESOURCE` | `https://mcp.<MEMORY_DOMAIN>` | Protected resource URL. |
| `OAUTH_AUDIENCE` | `OAUTH_RESOURCE` | Expected token audience. |
| `OAUTH_SCOPES` | `memory:mcp` | Comma-separated required scopes. |
| `OAUTH_JWKS_URL` | discovered from issuer | Optional explicit HTTPS JWKS URL. Discovery and JWKS requests reject redirects. |
| `OAUTH_AUTHORIZATION_SERVERS` | primary and additional issuers | Optional comma-separated authorization servers. Configured issuers are always published in protected-resource metadata. |
| `OAUTH_RESOURCE_DOCUMENTATION` | none | Optional resource documentation URL. |

## Cloudflare Access

Cloudflare Access is optional and independent of native API-key and generic OAuth authentication. `/memory/oauth` is reserved for the stateless Access MCP transport. Turning off its profile keeps the route unavailable; it never falls through to the native `/memory` handler. Access MCP clients use the configured MCP application audience and may carry a Cloudflare-signed audience list containing that value. The browser Viz profile similarly requires its own distinct audience to be present in the signed audience list; a token containing only the MCP audience cannot authorize Viz.

| Variable | Default | Requirement / purpose |
| --- | --- | --- |
| `ENABLE_ACCESS_MCP` | `false` | Enables the `/memory/oauth` MCP route. |
| `ACCESS_MCP_AUDIENCE` | none | Required when Access MCP is enabled; one exact audience copied from the MCP Access application. |
| `ENABLE_ACCESS_VIZ` | `false` | Adds signed browser JWT verification to Viz. Requires `ENABLE_VIZ=true` and `VIZ_PROXY_SECRET`. |
| `ACCESS_VIZ_AUDIENCE` | none | Required when Access Viz is enabled; must differ from `ACCESS_MCP_AUDIENCE` when both profiles are enabled. |
| `ACCESS_ISSUER` | none | Required HTTPS issuer shared by enabled Access profiles. Use the issuer advertised by the configured Access provider. |
| `ACCESS_JWKS_URL` | none | Required HTTPS signing-key URL shared by enabled Access profiles. Use the exact URL advertised by the provider; do not construct it from a presumed hostname suffix. |
| `ACCESS_ALLOWED_EMAILS` | none | Required comma-separated exact email allowlist. All accepted emails map to the single configured `MEMORY_USER`; this does not add tenant selection. |

Any partial Access configuration fails startup. Access JWTs must use RS256, verify against the configured issuer and signing keys, contain the required time claims and `type=app`, and carry an allowlisted email. The application ignores unsigned identity headers, cookies, and tool arguments. The MCP route rejects browser `Origin` headers, API-key query/header credentials, duplicate assertions, and Authorization values except a single forwarded `Bearer oauth:<opaque>` transport value.
