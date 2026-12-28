---
title: Optional AI memory features
description: Independent, experimental classification, recall ranking and catalog maintenance.
---

Personal Memory works without hosted inference, AI credentials or an AI catalog. Three features are independently optional and disabled by default:

| Feature | Selection |
| --- | --- |
| Periodic catalog maintenance | An explicitly selected generative endpoint and model |
| New-fact project classification | Off, Decisions or Jev |
| Recall candidate ranking | Off, Decisions or Jev |

**Experimental:** Transport and invariant tests do not establish classification or retrieval accuracy. Keep these features off for ordinary operation until a provider has passed the corresponding independent evaluation. Decisions and Jev do not generate catalog descriptions. A maintenance model has no direct mutation tools.

## Operator configuration

Set `MEMORY_AI_CONFIG_FILE` to a private mode-0600 JSON file. An absent variable disables all features. This path is server configuration; MCP clients cannot select endpoints or credentials. There is no online startup capability probe. Only active profiles require keys. The existing memory MCP API key is unrelated to inference keys.

A minimal disabled configuration:

```json
{
  "schema_version": 1,
  "catalog_dir": "/var/lib/personal-memory/context-catalog",
  "state_dir": "/var/lib/personal-memory/ai-state",
  "maintenance": {"enabled": false},
  "write": {"mode": "off", "provider": "none"},
  "read": {"mode": "off", "provider": "none"},
  "profiles": {},
  "egress": {"allowed_namespaces": [], "allowed_project_tags": [], "unassigned_namespaces": []}
}
```

Mount catalog and state directories on a persistent private volume. Use canonical paths, without symlink components. State and journals are private; do not publish them or commit them. The reader validates snapshot content and digest. Missing/corrupt catalog or exhausted storage/budget causes a baseline fallback or skipped maintenance run.

Judgment profiles use these exact current protocol/model/endpoint triples:

| Protocol | Model | Endpoint |
| --- | --- | --- |
| `decisions` | `gpt-6-luna` | `https://api.openai.com/v1/decisions` |
| `jev` | `jev-1.13.0` | `https://api.typesafe.ai/v1/systemone` |

Each hosted profile includes `key_file` pointing to a regular private mounted file. Profiles have optional `timeout_ms`; interactive read/write budgets remain bounded to one second. Write-shadow jobs use `write.shadow_timeout_ms`: omitted or zero preserves the 1000 ms default; explicit values must be 1–30000 ms. The write provider defaults to this shadow timeout; an explicit profile `timeout_ms` can impose a shorter deadline. Set both fields when increasing an existing profile. Read-shadow jobs remain bounded to one second. The runtime does not switch to another provider on failure. A model/version change requires contract and quality review.

A maintenance profile uses `protocol: openai-responses` or `openai-compatible-chat`, an explicit full endpoint URL, and the operator's `model`. Set `local: true` explicitly to permit HTTP for a local model server. Local unauthenticated profiles may omit `key_file`. Compatibility is checked by strict response validation; arbitrary models are not guaranteed to satisfy the proposal schema. A local gateway may itself forward data externally: review its configuration. See `docs/examples/catalog-maintenance.json` for a disabled-by-default standalone hosted-profile example. Its model, endpoint and key-file path are operator placeholders; `exampletag` is a static egress example that must be replaced with an admitted tag. A local profile can be configured separately, for example:

```json
{
  "protocol": "openai-compatible-chat",
  "model": "operator-chosen-local-model",
  "endpoint": "http://127.0.0.1:8000/v1/chat/completions",
  "local": true,
  "timeout_ms": 60000
}
```

This local profile fragment omits `key_file`; HTTP is accepted only because `local` is explicitly true. Replace its model and endpoint with the operator's compatible local server settings.

To activate a judgment feature, set its `mode` to `shadow` or `on`, `provider` to `decisions` or `jev`, and `profile` to an existing profile name. For maintenance set `enabled: true`, `scope: "catalog_only"`, `profile`, `interval_seconds`, and `max_projects_per_run` (1–32; default 4). The suggested interval is six hours, not a forced schedule. Omitted scope preserves the legacy `facts_and_catalog` behavior, including its historical fact sweep; choose `catalog_only` to avoid reading Qdrant facts. `max_facts_per_run` retains its legacy meaning only in `facts_and_catalog`. The default `catalog_publish: review` saves descriptive proposals for review. An explicit `evidence_bounded` policy permits the limited descriptive publication described below. Keep `grouping_apply: manual`; fact retagging requires a separate approved manifest. Maintenance is independent of write classification and recall ranking. There is no inference immediately on startup; the first maintenance tick follows the configured interval.

## Egress and budgets

With the default explicit policy, an empty egress allowlist permits no inference. `allowed_namespaces` and `allowed_project_tags` identify storage scope that can be shared. Every included project tag must be allowed; untagged facts require an explicit namespace in `unassigned_namespaces`. The source project is not used to bypass egress or select the subject. Catalog descriptions/examples and read queries are part of the disclosed payload. A single forbidden read candidate causes the entire ranking request to fall back.

Project catalog egress uses `egress.project_policy`, which defaults to `explicit` when omitted. In that mode, only tags named in `allowed_project_tags` are permitted, preserving the existing allowlist behavior. `registered` is a separate operator choice: it permits descriptions for eligible, persisted project registrations owned by this memory server, but only within explicitly allowed namespaces. Automatic registered grants apply to write classification and recall ranking only. Maintenance admission is controlled independently by `maintenance.project_policy`, described below; this write/read setting does not authorize maintenance processing. Registered mode grants access to current and future eligible project descriptions, so choose it with that scope in mind.

`egress.denied_project_tags` overrides both explicit and registered grants. In explicit mode, one forbidden catalog card rejects the whole catalog request, preserving existing behavior. In registered mode, denied or otherwise ungranted cards are filtered out of the provider catalog. Registered mode does not grant an unknown ordinary tag; it remains denied unless explicitly listed in `allowed_project_tags`. Draft or unresolved registrations, invalid or missing identity, foreign-owner entries, and identity-free legacy cards receive no automatic grant. Existing identity-free cards can still be allowed individually with an explicit tag grant. Registration is a local catalog operation and never sends a provider request. A successful registration can be used immediately without editing configuration or restarting the service.

In registered mode, the provider receives only eligible catalog cards granted by policy. Raw README text, submitted evidence excerpts, repository identity, private project key, and local evidence references are stripped before transmission. Project descriptions and documented examples can still be sent. For facts, optional origin metadata, and read candidates, scope is checked independently: a forbidden project tag in any of those inputs blocks the entire affected request rather than being silently removed. Life facts do not need their own project registration. Write classification remains restricted to project facts. Recall ranking in registered mode currently requires at least one permitted project card in the catalog, in addition to namespace permission; an empty or fully excluded catalog falls back to ordinary retrieval even for authorized life facts.

The example explicitly grants untagged `projects` facts through `unassigned_namespaces: ["projects"]`; combined with client opt-in this lets a new fact receive a project proposal. Leaving that list empty blocks untagged fact inference.

The approved egress-only example is `docs/examples/optional-ai/registered-projects-egress.json`. It contains only the exact `egress` configuration fragment and is not a standalone configuration file.

`shadow` also transmits data. It serves the ordinary baseline answer before bounded background evaluation. It does not change tags or increment recall counters a second time. Shadow jobs may be dropped when the queue is full. Hosted model retention follows the selected provider and account settings; feature flags do not create zero data retention guarantees.

No read/write provider retries or failover occur. Limits default to 1,000 calls and 2,000,000 input tokens per UTC day, with conservative 65,536-token reservations for unknown usage (131,072 when maintenance is enabled). Configure `limits.daily_calls`, `limits.daily_input_tokens`, and `limits.reservation_tokens`; Maintenance requires at least 131,072 reserved tokens. Implausible usage exhausts the day's allowance; corrupt ledgers disable inference. Usage is operational accounting, not a billing receipt. Raw prompts/responses and fact texts are not emitted into generic telemetry.

## Automatic project registration (R2)

The optional client-declared registry avoids manually preparing a catalog for every project. It is independent of the three AI switches and defaults to `off`:

```json
{
  "registration": { "mode": "client_declared" },
  "catalog_dir": "/var/lib/personal-memory/context-catalog"
}
```

This is a fragment of the optional-memory configuration, not a complete inference configuration. A fresh installation keeps maintenance, write inference and read inference off. To use optional AI, the operator separately configures a provider and feature, and chooses whether project descriptions may leave under the egress policy above. Write inference can additionally require per-request `allow_ai_processing=true` with `write.admission: "client_opt_in"`; this permission remains independent of the operator's provider and egress settings. Registration alone requires no model profile, API key, inference budget or maintenance worker. When enabled, the server advertises `ensure_project`. Updated client integrations call it before their first memory operation from an explicitly identified project. `recall_facts` and `search_documents` do not create projects implicitly.

The client sends `project_key`, `namespace: "projects"`, `name`, proposed `tag`, `summary`, and an `evidence` array of excerpts (`kind` and `text`); use an empty array when no excerpt is available. Use a persistent local UUID or a digest of a normalized repository identity with credentials removed. Reuse the same key across sessions, worktrees and local path changes. A Git repository is not required when the client can persist a stable key and the user declares the project. Do not submit absolute private paths, credentials, whole files or whole repositories. The server does not scan client machines or fetch arbitrary source URLs. Submitted evidence and private identity are not forwarded by write classification or recall ranking. Separately enabled maintenance can consume bounded client evidence under its static egress permissions, as described below.

Registration is bounded to 8 KiB, summary 2 KiB, four evidence excerpts totaling 4 KiB, and the existing 32-entry/64-KiB snapshot limits. `created` or `existing` returns `project_id`, the accepted `tag`, and `catalog_hash`. Description changes produce `proposed_update`; identity/tag conflicts produce `ambiguous`. A failed or unavailable registration leaves baseline memory usable. Client integrations skip the extra call when the capability is absent and cache successful registration for the session.

New cards are `declared`, not `approved`. They describe client-supplied context without claiming verified ownership. Stable identities are scoped to the configured memory owner; the current server has one deployment-wide `MEMORY_USER`, not separate catalogs per OAuth login. Do not expose a shared-owner instance as if it provided tenant isolation. Registered egress grants apply only to eligible declared or approved entries with a valid persisted identity and the current owner; they do not apply to drafts, unresolved entries, foreign owners, or legacy entries without identity. An explicit tag grant remains available for an existing identity-free card.

After registration, a client may supply the accepted tag as `source_project` with `source_kind: "client_declared"` when recording a fact. This records where the assertion came from, not its subject: an assistant can record a Health fact. An unsuccessful registration must not fabricate origin. Existing stored origins remain unchanged.

`recall_facts` accepts optional `project_context_id`. It is resolved under the configured owner and provides context only to optional AI relevance. It does not filter by project, widen the candidate pool, bypass lifecycle/quarantine checks or promote fact authority. An unknown or foreign identity is rejected. A fact or read candidate with a forbidden project tag blocks the full affected inference request. Document retrieval remains unchanged; the client can still register before `search_documents`.

Catalog maintenance has its own `maintenance.project_policy`, separate from write/read `egress.project_policy`. Omission keeps the existing `explicit` behavior based on `egress.allowed_project_tags`. Set it to `registered` only with `scope: "catalog_only"` and `grouping_apply: "manual"`. Publication defaults to `review`; an explicit `catalog_publish: "evidence_bounded"` permits automatic description publication without a mandatory human assessment. Fact-sweep combinations remain rejected. With `registration.mode: "client_declared"`, it admits every currently eligible, valid registered project in the configured `projects` namespace, including registrations accepted later while the worker is running. Static tag grants do not bypass registration identity in this mode. Denied tags and namespace restrictions still apply. Draft, unresolved, invalid, manual identity-free, revoked, and proposed-only registrations are not admitted.

Enabling registered maintenance authorizes the selected provider to process original client-declared project summaries and bounded original README/AGENTS excerpts for all currently and subsequently eligible registrations in that namespace. This is a recipient-dependent egress choice: each new valid registration becomes in scope without a per-project grant or restart. Registration is client-declared provenance, not independent verification of semantic truth. Fact `allow_ai_processing`, write/read inference policy, and maintenance admission are independent controls. Maintenance reads no historical facts, scans or retags no facts, and has no filesystem discovery. It sends retained original summaries and bounded original excerpts plus a read-only directory of admitted registered project names, tags and aliases (at most 32 entries and 8 KiB); the directory is not relationship evidence. It does not promote model-derived text into source evidence. Evidence is request-local and provider-safe, without owner, project key or project ID. The default `catalog_publish: "review"` retains proposals for inspection, leaves the active catalog unchanged, and requires manual review. Grouping remains manual.

The example `docs/examples/catalog-maintenance.json` keeps maintenance disabled by default while showing the registered-project opt-in with an empty static tag list. Choose the model and key file explicitly, review the egress scope, then enable maintenance deliberately. Provider permissions for classification do not also authorize sending original excerpts to a maintenance provider.

Keep the complete configuration in a private mode-0600 file, for example by copying the service config and running `chmod 600 /private/path/optional-ai.json`. `go run ./cmd/ai-maintenance status --config /private/path/optional-ai.json` is read-only and makes no provider or Qdrant requests. It reports configured scope/model, latest run ID and whether run history is available, along with the legacy last-dispatch summary. Status omits project names, source text, paths, keys, endpoints, provider errors and proposal IDs.

Every enabled worker invocation is journaled below `StateDir/maintenance-runs/`. Each run has immutable private `started.json`, numbered event records, and `completion.json` files. History is retained indefinitely; keep the state directory private and include it in the same durable storage/backup plan as the maintenance state. Records contain finite outcomes/reasons, counts, provider attempts and reported usage, plus exact draft filenames and SHA-256 references. A durable draft intent precedes saving; if the file landed but its saved-reference event failed, the reader verifies the bytes and shows `unconfirmed`. Observed saves and receipt reuse remain distinct events. Resolve draft filenames below `StateDir/maintenance/proposals/`. They never copy prompts, source excerpts, provider responses or raw errors. Missing or corrupt files and missing/corrupt proposal references are exposed by the reader instead of being silently omitted. Pre-upgrade invocations have no fabricated history.

Use `go run ./cmd/ai-maintenance history --config /private/path/optional-ai.json --limit 20` to inspect the newest records. Follow `next_cursor` with `--cursor CURSOR` for older records, or use `--run-id ID` to inspect one exact run. This command is read-only and performs no provider or Qdrant requests. Terminal outcomes are `succeeded`, `skipped`, `failed` or `interrupted`; `reason_code` distinguishes backoff, no changes, overlap, evidence skips and finite provider/state failures. A restart may mark an unfinished run `interrupted` only after taking the cross-process writer lock; it never retries inference. Keep proposals and snapshots during recovery, and publish any restoration as a reviewed generation against the current parent hash.

The CLI below remains available for import, diagnosis and recovery. Real client installation, live maintenance inference, production publication and deployment are separately authorized actions; local engineering checks do not establish their acceptance.

### Manual import and recovery

The CLI works with no credentials:

```sh
go run ./cmd/context-catalog validate --file /private/path/catalog.json
go run ./cmd/context-catalog import --file /private/path/catalog.json --output /private/path/reviewed.json
go run ./cmd/context-catalog publish --dir /private/path/catalog --file /private/path/reviewed.json --expected-hash ''
go run ./cmd/context-catalog export --dir /private/path/catalog --output /private/path/export.json
```

For subsequent publications, set `parent_hash` and `--expected-hash` to the current active digest. Publication rejects a changed parent. Snapshots must have `schema_version: 1`, `catalog_version`, RFC3339 `created_at`, and entries with approved `review_status`. Entries identify namespace/tag, description, ownership boundaries, examples and local evidence references. At most 32 entries and 64 KiB are supported per snapshot. Namespaces are the existing five namespaces; entries are not restricted to four experimental projects. Only the `projects` scope currently participates in automatic project classification.

Local evidence references are retained for review and stripped from provider payloads. Catalog entries are context, not an independent truth source. Client registration can create a declared project tag. Renaming, merging identities and replacing disputed descriptions require operator review. Historical assertions retain their temporal scope.

## Declared origin and write behavior

`store_fact` and `update_fact` accept optional `source_project` and `source_kind` (`user_declared` or `client_declared`). Both are required together. The server records an origin timestamp. This metadata identifies where a record was declared, not what it is about. It is preserved on updates unless explicitly replaced and round-trips through import/export. Existing records receive no fabricated origin.

Explicit caller grouping always wins, including legacy one-tag primary promotion. AI classification only considers new `projects` facts without a primary grouping. It adds allowed project grouping without removing existing tags. Update/import do not initiate classification. Unknown, multiple-owner, invalid and unavailable responses retain the ordinary metadata. Stored/duplicate status continues to describe persistence, separately from inference outcomes. The model never changes namespace, text, lifecycle, expiry, permanent flags or vectors.

## Recall behavior

The model sees the existing eligible semantic candidate pool, at most 20 candidates. It cannot recover an omitted fact. All namespace/tag/lifecycle/expiry/quarantine filters remain enforced. Relevance only changes ordering within an equal lifecycle authority tier; semantic scores and ranks stay intact. The existing lifecycle order is preferred canonical current (within 0.02 of the best current match), other current, disputed, historical, superseded. Invalid/incomplete results or none-relevant responses return the baseline. Actual returned facts receive recall increments once.

AI-ranked responses require candidate revalidation. The runtime may bypass caching for this optional mode to avoid publishing an order based on stale metadata. Ordinary disabled reads keep their existing cache behavior. Shadow comparisons sample eligible cache misses, rather than issuing another call for every cache hit.

## Maintenance review and explicit grouping changes

`shared_with` requires affirmative original evidence naming the other project and a shared component, artifact, joint maintenance or joint responsibility. Each card must cite its own source and explain the shared thing in `boundaries`. Mentions, separate ownership exclusions, common infrastructure, hosting, libraries and one-way integrations do not establish sharing. Directly evidenced dependencies may belong in `uses`; otherwise relationship arrays stay empty. Structural citation validation does not prove that these semantic conditions are satisfied, so review the actual excerpts before accepting a relationship.

`uses` is directed from the consuming project to the provider and represents source-supported current or explicitly when-configured consumption. Historical consumption belongs in explicitly historical `boundaries`, not an unqualified `uses` edge. Optional operator `historical_only` restrictions cannot be removed by generated output. Providing an API for a client does not establish that the provider uses the client. A named contract explicitly described as shared may establish `shared_with`, with card-scoped evidence, without transferring implementation ownership; a bare API dependency does not.

Legacy `facts_and_catalog` scope scans bounded fact pages as described below. `catalog_only` never reads Qdrant facts: it selects cards admitted by the maintenance-specific policy, packs each selected card with all its admitted original sources, and saves private proposal artifacts. Registered mode supports review proposals or explicitly enabled evidence-bounded description publication. Omitted `maintenance.project_policy` retains explicit per-tag grants for compatibility. Omitted scope keeps legacy `facts_and_catalog` behavior, including the historical fact sweep. Review proposals against original-source evidence, uncertainty and the catalog parent; generated text is not its own evidence.

Grouping application uses a separately approved, mode-0600 `factgrouping.Manifest` with exact point IDs, semantic fingerprints and before/after grouping. Stop **all writers**, including other clients and operator tools, before using:

```sh
go run ./cmd/ai-maintenance apply --manifest /private/path/approved.json --journal /private/path/apply-journal.json --qdrant-url http://isolated-qdrant:6333 --confirm-server-stopped
go run ./cmd/ai-maintenance rollback --manifest /private/path/approved.json --journal /private/path/rollback-journal.json --qdrant-url http://isolated-qdrant:6333 --confirm-server-stopped
```

These examples are operator commands, not authorization to run them on production. The CLI changes only tags, primary tag and a local grouping audit reference. A manifest must be approved explicitly. It compares metadata before dispatch and records intent first. A timeout after dispatch remains ambiguous; resume inspects state and does not blindly retry. Rollback only restores matching after-state and does not overwrite later edits. Partial operations remain visible in the journal. Catalog publication and Qdrant changes are separate operations.

## Disable and recover

Set write/read `mode: off` or maintenance `enabled: false` and restart the selected memory service in an approved deployment window. Do not delete catalog snapshots, proposal artifacts, journals, or `maintenance-catalog/projections.json`; the private checksum-bound projection cache preserves original client context independently of archiveable proposals. Disabling inference preserves already stored grouping; correcting it requires a reviewed manifest. To restore a former catalog, publish a reviewed equivalent generation with the current parent hash. This changes catalog context, not the tags of existing facts. Before rolling back to a binary that rejects the new configuration fields, remove `maintenance.scope` and `maintenance.max_projects_per_run` from the configuration first; keep the saved state, projection cache, and proposals private for later review.

## Evaluation and release boundaries

Build exact synthetic previews with `cmd/eval-ai-memory`. The public fixtures are structural, author-labelled examples, not proof of accuracy. Existing real campaigns remain immutable. Reference-audit-v3 human review and a new frozen holdout are still required. Compare Decisions, Jev and deterministic baselines on identical facts/candidates and catalog versions; evaluate write, read and maintenance separately. Model quality, API connectivity, valid JSON, invariant tests and target-host latency are distinct evidence.

No deployment, real-fact egress or production grouping changes are implied by building the optional layer. Deployment configuration in `personal_ai_stack` must be reviewed separately.

### Maintenance output compatibility

Maintenance profiles accept `output_mode: "schema"` (default strict JSON Schema) or `output_mode: "json"` for compatible models without schema support. JSON mode includes the proposal schema in the instructions and applies the same server validation. Protocol compatibility must be checked on synthetic data before real facts are allowed. The server does not install or start a local model runtime.

The worker stops creating proposals when 100 pending proposal files exist. Review and archive them explicitly before continuing; it does not delete unreviewed proposals. Failed sweeps use bounded backoff with jitter and persist a content-free outcome.

### Ordinary life facts and subject context

Project classification is eligible only for `namespace=projects` with no explicit
primary tag. Other namespaces keep ordinary writes without project inference.
Optional `subject_scope=non_project` also bypasses project inference, including
shadow work. A personal fact recorded from a repository can retain declared origin
without becoming a fact about that repository.

Clients may supply a bounded `subject_context` description of the actual component
the assertion concerns. It is stored as a client declaration and sent only under
the existing write egress policy, budget and final serialized 64 KiB limit. Treat
the description as untrusted data. Do not attach a repository's description to
unrelated life facts, and never include credentials or private paths.

The extended project rubric distinguishes known project, outside-catalog project,
positively non-project, multiple subjects without a primary and insufficient
context. Extended choices are used only when new subject fields are supplied;
legacy classification requests keep their original shape. Existing experiment
results therefore do not establish the quality of the extended rubric. Validate
it on synthetic inputs before transmitting new private life facts.

AI write classification applies only its selected primary project to grouping.
Client-supplied tags remain intact, including a tag that also appears in the
model's secondary recommendations. When classification selects a primary project,
secondary `related_tags` are retained only
as `recommended_related_tags` in private write journals (v2 for synchronous mode,
v3 for shadow mode); they are
advisory evidence and never become stored fact tags. Older schema-v1 journals
remain readable. The shared Decisions and Jev classifier rubric requires a
secondary project to own the actual component in the assertion or to have a
concrete interaction supported by its catalog description. Shared languages,
file formats, tools, generic workflows and merely possible integrations do not
support a secondary recommendation. Primary classification, abstention and the
explicit grouping bypass remain unchanged. The classify rubric version is
separate from the unchanged read-ranking rubric version.

Subject metadata does not authorize maintenance to move a fact between namespaces
or infer its origin. All optional AI features remain disabled by default.

### Maintenance uncertainty codes

`missing_evidence` contains exact codes: `ambiguous_subject`, `missing_ownership`, `insufficient_evidence`, `catalog_gap`, or `shared_ownership_unclear`. Free-form explanations and code prefixes are rejected. The request schema and instructions must describe those same values. A proposal with missing evidence remains for review and is not automatically published under `evidence_bounded`.

### Recording origin and subject inference

The runtime write classifier omits recording origin from both synchronous and
shadow provider requests. Origin remains stored provenance and round-trips through
normal reads and import/export. Only the assertion, optional subject scope/context,
and approved catalog describe its project subject. Existing origin egress checks
remain conservative. Evaluators retain an explicit origin input for historical
wire replay and diagnostic comparisons; this does not enable runtime forwarding.

Personal life facts and cross-project technical preferences use explicit
`personal` or `tech` namespaces and bypass project inference. Project inference
remains optional and disabled by default. Removing origin input does not establish
model accuracy or authorize production activation.

### Maintenance response model identifiers

Maintenance profiles can set an optional `response_models` array (maximum 16
explicit identifiers) when a provider returns a snapshot identifier for a requested
model alias. The requested `model` and these exact identifiers are accepted;
other identifiers remain invalid. No prefix or automatic alias matching occurs.
This option is restricted to maintenance protocols and does not change the pinned
Decisions/Jev judgment adapters.

### Per-request write admission

Set `write.admission` to `client_opt_in` to require an explicit boolean
`allow_ai_processing=true` on each eligible `store_fact` request. Missing or false
preserves baseline storage without allocating AI work or budget; other types are
rejected before storage. The permission covers this assertion and submitted
subject context for write classification only. It is not persisted or reused by
read, maintenance, update or import. Existing explicit grouping and non-project
bypasses still apply.

The flag cannot override feature switches, budgets or the operator egress policy.
With the default explicit project policy, every eligible owner-scoped catalog card
must be permitted or the request falls back. Registered policy filters ungranted
cards from the provider catalog, while a forbidden fact or origin still blocks the
entire affected request. Recording origin is neither consent nor subject evidence.

Omission of `write.admission`, or `operator_policy`, retains the earlier operator
policy behavior. `client_opt_in` must be explicit for restricted shared-server
shadow. Admission is unsupported on read configuration. The preparation example
`docs/examples/optional-ai/decisions-scoped-shadow-preparation.json` starts with
empty project-tag and unassigned-namespace allowlists: approve and enumerate the full catalog, then explicitly permit unassigned projects before
activation. It is not a deployment instruction or a live enablement.

Disable write inference to roll back behavior. Remove the new admission property
before using an older binary whose strict loader does not recognize it.

### Write-shadow terminal outcomes

Private `write-audits` journals now record `failed` outcomes with a fixed `reason_code` and elapsed `duration_ms`, alongside existing `decided` and `abstained` proposals. Codes include `timeout`, `canceled`, `provider_auth`, `provider_rate_limit`, `provider_http`, `provider_transport`, `invalid_response`, `invalid_request`, `catalog_unavailable`, `egress_denied`, `budget_unavailable`, `queue_full` and `provider_unavailable`. No raw error, provider body, assertion or credential is stored in these fields. The existing private operator journal retains its point reference and grouping metadata; it is not telemetry. Bypassed or duplicate writes create no inference job or journal. Queue saturation records a failed job without calling the provider. Graceful cancellation records queued failures; a hard kill can still lose jobs. Version-3 shadow journals save a pending record before queueing, allowing clients to detect interrupted or expired work without resuming it. Journal persistence failure produces a fixed warning and cannot be recorded in the unavailable store.

A failed shadow job never changes stored grouping. Unknown usage reservations remain conservative after a timeout; `pending` does not mean the request is still executing. No automatic retry or provider fallback is added. Older binaries reject `shadow_timeout_ms`; rollback restores the previous image and configuration together.

### Bounded classification request size

Write classification keeps primary-selection and abstention instructions in the
primary question. Each related-project question carries independent, concise
evidence and trust rules; it does not rely on another question's instructions.
The write rubric identifiers are `optional-ai-primary-only-v4` and
`optional-ai-primary-only-subject-v4`. Read-ranking instructions are unchanged.

Decisions and Jev serialize the complete eligible catalog without truncating
candidates. The final provider-specific JSON request must fit within 64 KiB.
Larger payloads fail locally as `invalid_request`, before budget reservation or
HTTP dispatch, and preserve baseline grouping. Catalog growth may still exceed
this cap; compact instructions do not guarantee that every catalog will fit.


### Reading a write recommendation through MCP

With write AI in `shadow` mode, `get_write_recommendation(operation_ref)` reads an
existing judgment. Successful eligible writes return `ai.operation_ref` after a
private pending journal is saved; the text fallback includes `ai_operation_ref`.
It is a random 32-character lowercase hexadecimal handle, not an authentication
credential. The existing `/memory` authentication and configured deployment owner
apply. Clients sharing credentials are not separate memory identities.

The tool returns `pending`, `decided`, `abstained`, `failed`, `outdated`,
`not_found` or `unavailable`. Every response has `applied: false`. Only a fresh
`decided` result exposes `suggested_primary_tag` and `recommended_related_tags`.
Abstentions preserve `subject_decision` and validated `missing_context_codes`.
Failures expose fixed reason codes. No fact text, component context, point ID,
owner identifier, path, model explanation or raw journal is returned.

Reading performs no provider calls, embedding, budget reservation, recall-counter
increment or fact mutation. After an initial read, allow at most one delayed
follow-up for `pending`, then retain the reference for a later explicit check.
Do not apply recommendations automatically. Explicit client tags remain
unchanged. Off mode, denied admission and duplicate writes create no new
recommendation operation. The lookup tool is registered only in shadow mode.

New private schema-v3 shadow journals bind the reference to owner, point, a
canonical input fingerprint, catalog generation and runtime instance. Changed
facts, visibility or catalogs suppress suggested tags. Recall telemetry is
excluded from the fingerprint; a random server-generated shadow creation marker is included to detect
deletion and recreation. Import discards the marker even when replaying the
original creation timestamp. A pending operation from a different runtime reports
`failed/interrupted`. Abandoned pending work expires after nine times the larger
of the configured write-shadow timeout and the one-second read-job timeout,
plus one second of scheduling grace. A failed terminal save therefore cannot
leave a readable pending operation pending forever. This is a status expiry
bound, not a completion-latency guarantee.

Version-2 and older journals remain private operator artifacts; the new lookup
refuses them. No migration or automatic conversion occurs. An initial journal
failure leaves the fact stored and returns an unavailable AI outcome without a
reference. Current fact/catalog observations can become stale after lookup;
reading a suggestion does not authorize its application.

See the repository example `docs/examples/write-recommendations-client.md` for
requests and status handling. Local synthetic protocol verification is distinct
from installing an updated proprietary client or deploying this server version.


## Dashboard AI Review

The protected Memory Dashboard includes an **AI Review** tab at `/viz/ai-review`. It reads the existing durable maintenance journal and checksum-verified catalog proposals. Reading history or saving a human assessment does not invoke a model, publish a catalog, or modify facts. The recorded model is shown for each run; no model family is hardcoded in the dashboard.

The initial observation window is the last 14 browser-local calendar days. Date filters show the browser timezone and convert local day boundaries to UTC instants, including daylight-saving transitions. Older runs remain available through pagination and date filters. Failed, interrupted, skipped, missing and corrupt records remain visible, including runs without drafts. Unknown usage is displayed as unknown. Assessments and proposal versions are quality evidence separate from service reliability; repeated identical proposals and unreviewed proposals are not new accepted changes. Incomplete scans are identified explicitly.

A proposal detail separates the original client description and available evidence, the catalog at the time of the run, the proposed fields, and the current catalog. Missing historical sources are marked unavailable rather than reconstructed from the latest state. Review historical relationships as historical; a dependency mention is not evidence of a currently enabled integration.

Per-project assessments are **Acceptable**, **Needs correction**, or **Reject**, with a reason and optional note. Saving an assessment is not approval to publish. Assessments are bound to the exact run, proposal digest, project and compared entry versions. Concurrent edits are rejected instead of overwriting another reviewer. Changing the current catalog marks drift while retaining the recorded assessment.

Assessment writes require the existing authenticated Viz route, JSON and the exact configured public origin `https://mcp.<MEMORY_DOMAIN>`. Forwarded browser headers do not grant write access. With no configured domain, production wiring keeps assessment writes unavailable. An isolated fixture can explicitly configure a loopback origin. No new browser credentials or provider keys are required.

Keep `StateDir/maintenance-reviews/` private and include it in durable backups alongside `maintenance-runs/`, maintenance proposals, catalog snapshots and original-source projections. Review records survive application restart and have no automatic two-week expiration. Disabling scheduling preserves existing review history. Rolling back the UI or application must retain these files; do not delete review state to revert a frontend release.

### AI Review sign-in recovery

The reverse proxy may redirect an expired browser session to Authentik before a save reaches the application. AI Review intercepts API redirects instead of following a cross-origin login with `fetch`. It displays a sign-in message and a same-origin **Sign in again** link that opens another tab. Sign in there, return to the original assessment form, and explicitly save again. The original tab retains its unsaved note and verdict in memory; closing or reloading it discards unsaved inputs. No write is automatically retried. Revision and catalog bindings are revalidated normally, and review assessments never publish catalog changes.


### Automatic description versions and restoration

Maintenance remains optional and disabled by default. New installations default to
review publication, and the operator chooses the model. Automatic publication
changes description fields only; stable registration identity, original declaration,
client evidence, facts, tags, namespaces and lifecycle remain protected. Generated
versions are model-derived, never labeled human-approved. Missing evidence,
unresolved proposals, changed sources, held cards and generation conflicts retain a
draft rather than bypassing validation. A model-generated description is not source
evidence for the next run.

Catalog snapshots and catalog-operation journals are permanent private state.
Every publication records an intent before advancing the active pointer and an
applied receipt afterward. Interrupted operations are reconciled against verified
snapshot history; ambiguous storage blocks automatic publication. Maintenance
versions link their producing run, immutable proposal, configured model and rules.
Legacy snapshots remain inspectable with unknown provenance rather than invented
approval or model metadata. No-op descriptions do not create another version.

AI Review exposes per-project version history and a field comparison with the active
description. Preview restoration before confirming **Restore and pause**. Restoration
copies only that card's historical description into a new current generation; it
preserves other cards and newer registrations. Exact generation, entry and original
source checks reject stale previews or changed identity. A restore creates a durable
publication hold so the maintenance model cannot immediately reapply the discarded
version. Explicit **Resume automatic publication** removes that hold without invoking
inference or republishing in the same request. Restore failures may leave a protective
hold; inspect the operation receipt before resuming.

A lost mutation response is resolved by operation ID. The browser does not blindly
retry restoration or resume. Historical versions, receipts and holds survive restart.
Back up the complete catalog directory together with `ai-state`, including source
projections, proposals, run history and assessments. Never restore the entire active
pointer to an old snapshot to undo one description. To stop future automatic changes,
select review publication; to roll back to an older binary that disallows registered
automatic publication, change the policy to review before starting that binary.
