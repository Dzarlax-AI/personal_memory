---
title: MCP tools
---

Memory writes: `store_fact`, `update_fact`, `set_fact_lifecycle`, `verify_fact`, `replace_facts`, `delete_fact`, `forget_old`, and `import_facts`.

Memory reads: `recall_facts`, `list_facts`, `find_related`, `review_memory`, `get_stats`, `list_tags`, and `export_facts`.

When enabled, RAG adds `search_documents` and `reindex_documents`.

When RAG is disabled, its two tools are not registered on `/memory`. When Viz is disabled, the `/viz` route is absent.

Default recall returns valid, non-expired current facts. Lifecycle history requires explicit inspection modes. See the [lifecycle contract](../../lifecycle/fact-lifecycle-contract/).

## Optional project registration

When `registration.mode` is `client_declared`, `/memory` also advertises `ensure_project`. It accepts `project_key`, `namespace: "projects"`, `name`, `tag`, `summary`, and an `evidence` array (possibly empty). It registers declared project context. Only `created` and `existing` supply an active identity for clients; changed declarations create a proposal.

Reads never register projects. `recall_facts` still accepts the former
`project_context_id` argument and ignores it.

To enable registration, set `MEMORY_AI_CONFIG_FILE` to a private mode-0600 file:

```json
{
  "schema_version": 1,
  "catalog_dir": "/var/lib/personal-memory/context-catalog",
  "registration": {"mode": "client_declared"}
}
```

Keep `catalog_dir` on a persistent private volume without symlink components.
The catalog holds at most 128 projects. `cmd/context-catalog` exports, validates,
and publishes a reviewed catalog.

## Optional assertion subject on writes

`store_fact` and `update_fact` accept optional `subject_scope` (`project`,
`non_project`, or `unknown`) and `subject_context` (at most 2048 UTF-8 bytes).
Supplying context without scope means `unknown`. These are untrusted client
declarations about the assertion, separate from `source_project` recording origin.
They never change the explicit namespace or replace explicit tags.

A life fact belongs in `personal` and needs no project registration, catalog
or project tag. General technical preferences belong in `tech`. A conflicting namespace/scope
returns `subject_decision: namespace_scope_mismatch` while preserving the ordinary
write and its explicit metadata; the client must correct placement explicitly.

The validated client declaration is stored under payload `subject`, exposed in
structured recall and retained by export/import. Updating text without replacement
subject fields clears the old declaration to avoid stale component context.
Unchanged text preserves it.

## Memory review

`review_memory` lists current facts that may need cleaning up. It is read-only:
it does not change facts, run an AI model, or count as a recall. The connected
assistant reads the candidates, proposes changes, and applies the ones you
confirm with `update_fact`, `set_fact_lifecycle`, or `delete_fact`.

Call it without `kind` for counts, then with one of these kinds:

| Kind | Facts listed |
| --- | --- |
| `similar` | Pairs with close meaning, most similar first. `different_numbers` marks pairs whose versions, dates, or amounts differ. |
| `expired` | Past `valid_until`. Recall already hides them. |
| `unverified` | Neither changed nor verified within the period set for the namespace, most recalled first. Requires `VERIFY_AFTER_DAYS` or, for permanent facts, `VERIFY_PERMANENT_AFTER_DAYS`. |
| `unused` | Not permanent, and neither changed nor recalled for `days` (90 by default), longest unused first. Dates more than one day in the future are ignored. |
| `ungrouped` | No `primary_tag`. `suggested_primary_tags` lists the fact's tags that already group other facts in the same namespace. |

A candidate is not necessarily wrong. Similar facts can both be correct, and an
unused fact can still matter. The server does not remember earlier decisions, so
a pair you chose to keep appears again.

`min_similarity` changes the lowest similarity for pairs. Its default is the
configured `mutation` threshold. Results are paged with `limit` (10 by default,
at most 50) and `offset`. The comparison covers at most 3,000 unexpired facts;
set `namespace` in a larger memory.

## Temporary facts

Use `store_fact` with `temporary=true` for a record that is true only at the
moment: a release, build identifiers, an open pull request, an interim status.
The server sets `valid_until` to `TEMPORARY_FACT_DAYS` from today and returns it.
After that date recall no longer returns the fact, except with
`lifecycle_mode=as_of` and an earlier date. `list_facts`, `export_facts`, and Viz
still show it, and `review_memory` lists it as `expired`.

Leave it out for decisions, rules, preferences, and how things are built.
`temporary` cannot be combined with `permanent` or `valid_until`.

A fact with an end date, even an expired one, still blocks storing a near copy. In
that case `message` in the `store_fact` response gives the date and says how to
update the stored fact with `update_fact`.

## Replacing a fact

When something changed, store the new fact with `replaces`, a list of the `point_id`
values that are no longer true. The old facts become `superseded`: default recall
stops returning them, while `lifecycle_mode=history` still does. The response lists
them in `replaced`.

If the new fact is already stored, call `replace_facts` with `new_point_id` and
`old_point_ids`. `store_fact` suggests this in `message` when it finds a related
current fact. Similar facts can both be right, so compare the texts first.

If `not_replaced` is present, the new fact is stored but those old facts were not
confirmed as replaced. Call `replace_facts` with their IDs; repeating it is safe.

Use `update_fact` instead to correct the wording of a fact: it does not keep the old
text. `supersedes` records only a link and leaves the old fact current.

## Fact verification

An old fact is not necessarily wrong, but it may be out of date. When the operator
sets `VERIFY_AFTER_DAYS`, or `VERIFY_PERMANENT_AFTER_DAYS` for permanent facts,
`recall_facts` adds two fields to a current fact that was neither changed nor
verified within the period of its namespace:

- `needs_verification`: always `true` when present;
- `days_since_confirmed`: days since the latest of `created_at`, `updated_at`, and
  `verified_at`.

Facts in namespaces without a period are never marked. The mark is a hint: it does not change rank, visibility, or the stored fact.

After checking a marked fact against its source:

- if it is still true, call `verify_fact` with its `point_id`;
- if it changed, store the new fact with `replaces`, or call `update_fact` if the old
  text is not worth keeping;
- if you cannot check it, tell the user how old it is.

`verify_fact` changes only `verified_at` and accepts only valid, unexpired current
facts. The server cannot know whether the fact was really checked.

## Document search contract

`search_documents` accepts `mode="hierarchical"`, `mode="flat"`, or
`mode="hybrid"`. Omit `mode` to use the mode configured by the operator, which is
hierarchical unless changed. Hybrid search combines similarity of meaning with
exact words, so it also finds ticket numbers, file names, and rare terms. It
returns an error when the operator has not enabled it. Hybrid results add
`matched_by` (`meaning`, `words`, or both), show fragments with the same text
once, and set `score` to `null` when only words matched. Hybrid search always
ranks the closest fragments first; it does not decide whether they answer the
question.

It returns only fully validated, sealed document generations. A response with
`incomplete: true` includes `rejected_candidates` counts: `legacy_unverified`
means an older index layout has not been reindexed; `out_of_root` means a stored
path is outside `RAG_DOCUMENTS_DIR`; and `stale_generation` means an older
generation matched semantically but was withheld rather than attaching its score
to newer content.

### RAG upgrade requirement

After upgrading an RAG-enabled service that already has document chunks, run a
normal reindex from the configured source directory before relying on document
search. Older unsealed chunks are deliberately not returned, rather than being
treated as published. Reindexing is separate from application startup and is
not automatic; it does not migrate fact-memory data.
