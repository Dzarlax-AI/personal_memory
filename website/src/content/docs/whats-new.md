---
title: What's new
description: Unreleased context-correctness improvements and upgrade notes.
---

## Unreleased: replacing facts

- `store_fact` accepts `replaces`, a list of facts that the new one makes untrue.
  They become `superseded` and leave default recall, but keep their text in history.
- The new `replace_facts` tool does the same for a fact that is already stored.
- When `store_fact` finds a related current fact, the response explains how to
  replace it. Nothing is replaced automatically.

If your MCP gateway approves tools by schema, approve `replace_facts` and review
`store_fact` again after upgrading.

## Unreleased: temporary facts

- `store_fact` accepts `temporary=true` for releases, open pull requests, and
  interim statuses. The server sets their expiry to `TEMPORARY_FACT_DAYS`, 90 by
  default.
- When `store_fact` finds the same fact with an end date, the response explains how
  to extend it or remove the date.

## Unreleased: fact verification

- `VERIFY_AFTER_DAYS` sets, per namespace, after how many days a fact should be
  checked again, for example `work=90,tech=180`. It is empty by default, which
  turns the feature off.
- `recall_facts` marks facts past that period with `needs_verification` and
  `days_since_confirmed`. The mark does not change their order or visibility.
  Permanent facts have a separate setting, `VERIFY_PERMANENT_AFTER_DAYS`, which is
  also empty by default.
- `get_operational_context` and `GET /memory/operational` show the same mark in
  their text.
- `review_memory` lists the same facts with `kind="unverified"`.
- The local Compose files list the verification and temporary-fact settings.
- The Viz memory list shows the mark and can filter by it, most recalled first.
- The new `verify_fact` tool records that a fact is still true. It changes only
  `verified_at`.

If your MCP gateway approves tools by schema, review `store_fact`,
`recall_facts`, and `review_memory` again after upgrading.

## Unreleased: fact integrity

- `update_fact` accepts `valid_until`: a date sets the expiry, an empty string
  removes it, and omitting it keeps the current one. Previously it was ignored.
- `store_fact`, `update_fact`, and `import_facts` reject a `permanent` value that is
  not a boolean. Previously a string such as `"true"` was stored as is or read as
  false.
- `recall_facts` and `list_facts` declare their `tags` filter, and spaces around the
  commas no longer prevent a match.
- `recall_facts` answers even when recall counters cannot be updated. The server
  logs a warning.
- OAuth tokens with an unknown key ID cause at most one key download in 30 seconds.
  A failed download can be retried after 5 seconds.
- `cmd/maintenance analyze` reports relationships to facts that do not exist.
- The project catalog holds 128 projects instead of 32, and up to 1.5 MiB instead
  of 64 KiB. Back up the whole catalog directory before upgrading. An earlier server
  version cannot use a catalog whose current or previous generations exceed its
  limits, so to downgrade, restore that backup instead of publishing a smaller catalog.
- Client integration bundle 0.4.0 drops the instructions for the removed
  `get_write_recommendation` tool.

## Unreleased: recall ranking

- `recall_facts` prefers a canonical fact over ordinary facts only when its
  similarity is within 0.02 of the best current match. Previously any canonical fact in the candidate
  pool ranked ahead of every ordinary fact, even when it was barely related to
  the query. Stored facts and similarity scores do not change.

## Unreleased: duplicate detection

- `store_fact` and `import_facts` no longer reject a fact as a duplicate when its
  digits differ from the stored one, for example a new version, date, or amount.
  The stored fact is returned in `related_facts` instead. The same value written
  in another format, such as `1,000` and `1000`, also counts as different. A
  changed sign alone, such as `-5` and `5`, is not detected.
- A long series of similar facts with different numbers no longer blocks new
  facts. The duplicate check now looks at up to 1,000 similar facts, not 20.

## Unreleased: memory review

- The new read-only `review_memory` tool lists similar, expired, long unused, and
  ungrouped facts. Ask your assistant to check your memory; it proposes changes
  and applies the ones you confirm. No AI model runs on the server.

## Unreleased: server-side AI removed

- Periodic catalog maintenance, write classification, recall ranking, the
  `get_write_recommendation` tool, the AI Updates dashboard tab, and the
  `ai-maintenance` command are removed. They were experimental and off by default.
  Use `review_memory` with your assistant instead.
- Facts, their tags, and the project catalog do not change. Project registration
  keeps working with an existing `MEMORY_AI_CONFIG_FILE`; the server ignores the AI
  settings in it and logs a warning if any were enabled.
- `allow_ai_processing` and `project_context_id` are no longer advertised. Clients
  that still send them get the same results as without them.
- The inference key and the `state_dir` directory are no longer used. Delete them
  when you no longer need the run history.

## Unreleased: built-in Todoist removed

- The `/todoist` endpoint and its seven tools are removed. The endpoint was off
  by default. If you use it, connect a separate Todoist MCP server and check that
  it works before upgrading.
- `ENABLE_TODOIST` and `TODOIST_TOKEN` are ignored. The server logs a warning when
  its environment contains `ENABLE_TODOIST=true`, for example from `.env`. Remove both from your configuration.
- The client rule stays: tasks belong in Todoist, not in memory.

## Unreleased: hybrid document search

- `search_documents` can combine meaning with exact words. Enable it with
  `"search_mode": "hybrid"` in the RAG binding of the embedding profiles file.
  Set `word_stemmer` to match different forms of a word in one language.
- Copies of the same fragment appear once in hybrid results.
- `merge_short_chunks` joins bare headings and one-word replies to the next
  fragment, so they no longer take places in the results. Enabling it embeds
  every document again.
- Existing configurations keep their search mode and document index.

## Unreleased: reliability

- The recall cache now works for its full `CACHE_TTL`. Previously each recall
  cleared it within about 100 ms. It is limited to 512 entries, and Viz tag
  edits clear it.
- `update_fact` keeps `supersedes` and `superseded_by` links valid when a fact
  gets a new point ID.
- The first backup is due one interval after the newest snapshot, so frequent
  restarts no longer prevent backups. The first start after upgrading creates a
  snapshot immediately if the newest one is older than the interval.
- The new `/ready` endpoint checks Qdrant and the memory embedding backend.

Links broken by earlier updates are not repaired automatically.

## Unreleased: threshold calibration

- `personal-memory-migrate-embeddings --mode calibrate` suggests the `dedup`,
  `related`, `mutation`, and `viz` thresholds for a new embedding model from your
  own facts. It only reads the collection. You review the values and add them to
  the profiles file. It requires at least 200 active facts.

## Unreleased: MCP and Qdrant versions

- The server supports the stateless MCP `2026-07-28` protocol. Clients that
  start with `server/discover` connect without a failed first request.
  Session-based clients keep working, and tool definitions are unchanged.
- Local release assets pin Qdrant 1.20.0 instead of 1.17.0. Take snapshots and
  read [Upgrade and rollback](../operations/upgrade-rollback/) before upgrading.

## Unreleased: context correctness

This release hardens the boundary between stored context and what a client is
allowed to treat as current, complete, and safe to use.

### More explicit fact outcomes

- A deterministic fact ID is no longer silently overwritten by `store_fact` or
  `import_facts`.
- Ambiguous writes and saturated recall windows are reported explicitly instead
  of being presented as ordinary absence or success.
- Expiry uses one strict UTC calendar-date rule across runtime and evaluation.

### Safer document retrieval

- Document search returns only sealed, fully validated RAG generations; it does
  not mix old and partial replacements.
- A stale generation's score is never attached to newer document text.
- Stored candidates outside `RAG_DOCUMENTS_DIR` and malformed Qdrant point IDs
  are rejected before they reach a client.
- The public document-search modes are `hierarchical` and `flat`.

### Upgrade note for RAG operators

Existing unsealed RAG chunks are intentionally withheld as
`legacy_unverified`. After upgrading an RAG-enabled service, run a normal
reindex from the configured documents directory before relying on
`search_documents`. This is an explicit operator action: application startup
does not automatically reindex, and no fact-memory migration is involved.

See [MCP tools](../reference/tools/) for the response contract and the
[upgrade guide](../operations/upgrade-rollback/) for the normal deployment
boundary.

## Unreleased: optional Cloudflare Access profiles

Cloudflare Access can now protect the separate stateless `/memory/oauth` MCP
route and can add signed browser authentication to Viz alongside its existing
proxy secret. Both profiles are default-off. Native `/memory` API keys and
optional generic OAuth remain independent. Access identities are checked
against an explicit email allowlist and map to the existing `MEMORY_USER`.
Both profiles accept additional signed audiences while requiring their own
configured application audience. This fixes Viz rejecting valid Cloudflare
browser assertions with multiple audiences; MCP-only and foreign-only tokens
still cannot authorize Viz. Its proxy-secret and CSRF checks remain required.
See the [Access migration guide](../operations/cloudflare-access/) for
configuration, validation, and rollback.

## Unreleased: project registration

### Automatic project context

An updated MCP client can call `ensure_project` using bounded repository evidence
before its first project-related memory operation. Registration
is explicit, idempotent and opt-in; hooks never
register projects or store facts automatically. Ambiguous identities and changed
summaries remain proposals rather than silently replacing an accepted identity.

### Facts without a project

Personal life facts and cross-project technical preferences need no project
catalog. Clients choose an explicit namespace from the assertion.
Optional `subject_scope` and `subject_context` describe what a fact concerns.
Recording origin is stored separately. A repository origin never supplies proof
of project membership.

### Upgrade and acceptance boundary

Existing clients can continue ordinary writes without the new fields. There is
no automatic migration or fact regrouping. Deploying the
server does not install updated client instructions: integration bundle 0.2.0
must be installed or updated separately at the operator's explicit client root.
For ChatGPT, the official UI/admin step remains necessary.

See the [integration bundle guide](../integration-bundle/guide/) for installation.
