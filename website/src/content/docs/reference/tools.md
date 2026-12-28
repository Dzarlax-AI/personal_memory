---
title: MCP tools
---

Memory writes: `store_fact`, `update_fact`, `set_fact_lifecycle`, `delete_fact`, `forget_old`, and `import_facts`.

Memory reads: `recall_facts`, `list_facts`, `find_related`, `review_memory`, `get_stats`, `list_tags`, and `export_facts`.

When enabled, RAG adds `search_documents` and `reindex_documents`; Todoist adds `get_projects`, `get_labels`, `get_tasks`, `create_task`, `update_task`, `complete_task`, and `delete_task`.

When RAG is disabled, its two tools are not registered on `/memory`. When Todoist is disabled, the `/todoist` route is absent. When Viz is disabled, the `/viz` route is absent.

Default recall returns valid, non-expired current facts. Lifecycle history requires explicit inspection modes. See the [lifecycle contract](../../lifecycle/fact-lifecycle-contract/).

## Optional project registration

When `registration.mode` is `client_declared`, `/memory` also advertises `ensure_project`. It accepts `project_key`, `namespace: "projects"`, `name`, `tag`, `summary`, and an `evidence` array (possibly empty). It registers declared project context without model inference. Only `created` and `existing` supply an active identity for clients; changed declarations create a proposal.

`recall_facts` accepts optional `project_context_id` for the configured owner's project. It supplies context to optional AI ranking without changing filters, lifecycle authority or retrieval candidates. Reads never register projects implicitly. See [optional AI configuration and limits](../../operations/optional-ai/).

## Optional assertion subject on writes

`store_fact` and `update_fact` accept optional `subject_scope` (`project`,
`non_project`, or `unknown`) and `subject_context` (at most 2048 UTF-8 bytes).
Supplying context without scope means `unknown`. These are untrusted client
declarations about the assertion, separate from `source_project` recording origin.
They never change the explicit namespace or replace explicit tags.

A life fact belongs in `personal` and needs no project registration, catalog,
inference provider or project tag. General technical preferences belong in `tech`.
Explicit `non_project` bypasses project inference. A conflicting namespace/scope
returns `subject_decision: namespace_scope_mismatch` while preserving the ordinary
write and its explicit metadata; the client must correct placement explicitly.

Optional project inference reports its decision in `ai.subject_decision`:
`known_project`, `other_project`, `non_project`, `multiple_projects`, or
`insufficient_context`. These are outcomes, never stored as synthetic project tags.
Only a validated known-project decision can apply inferred grouping.

The validated client declaration is stored under payload `subject`, exposed in
structured recall and retained by export/import. Updating text without replacement
subject fields clears the old declaration to avoid stale component context.
Unchanged text preserves it. Updates and imports do not run project inference.
Legacy calls without either optional field retain the original judgment wire format.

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
| `unused` | Not permanent, and neither changed nor recalled for `days` (90 by default), longest unused first. |
| `ungrouped` | No `primary_tag`. `suggested_primary_tags` lists the fact's tags that already group other facts in the same namespace. |

A candidate is not necessarily wrong. Similar facts can both be correct, and an
unused fact can still matter. The server does not remember earlier decisions, so
a pair you chose to keep appears again.

`min_similarity` changes the lowest similarity for pairs. Its default is the
configured `mutation` threshold. Results are paged with `limit` (10 by default,
at most 50) and `offset`. The comparison covers at most 3,000 unexpired facts;
set `namespace` in a larger memory.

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
