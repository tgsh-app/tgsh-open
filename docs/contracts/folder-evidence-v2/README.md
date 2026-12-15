# Why a chat appears in a folder

[Русский](README.ru.md)

**Draft exchange format.** This directory specifies offline evidence for a folder observation. No new CLI option or database migration is implied. Use [the existing overview](../account-overview-v1/README.md) for v1. A v1 reader must never receive new fields disguised as v1.

In [sample 101](examples/101.json), folder 2 explicitly includes two users. Only user/7 was observed. Keep user/8 in the rule and report one confirmed member and one unresolved reference. In folder 3 chat/7 qualifies by group and unread count. It is distinct from user/7. In [sample 202](examples/202.json) the same keys belong to another account. Never join these observations. All data is fictional.

## Reading the draft

1. Require an explicit v2 selection. Validate the [envelope](overview.schema.json) and the original v1 document in `base`, including all semantic checks. The version is independent of SQLite. Reject an unknown version, repeated object fields, extra fields or truncated input. Never silently retry a malformed v2 as v1.
2. Validate [evidence](schema.json) using JSON Schema 2020-12 with date-time checks. Resolve both relative references locally. Every field is required. Only explicitly nullable fields may be unknown. Validate canonical decimal identifiers in range. Reject duplicate keys within a collection even when payloads differ. Unique folder IDs must match the observed rules. Preserve pin order.
3. Match the owner and the folder observation in `base.folders`. Use the folder scan, which can differ from the selected inventory. The observation key is owner, source and folder scan time. Validate each rule against its folder ID and time. Reject conflicting data for a repeated observation. Do not select by title, array index or closest clock. Never use later facts beyond the requested cutoff. When no folder observation exists, use unavailable scope and empty collections.
4. Only typed user, chat and channel keys are valid in this envelope. A generic producer may use a local `native/` key in the shared schema. That alone proves no cross-source identity. The evidence must cover every current key exactly once, including nonmembers. Require equality with the scan keys when available. `history` is disjoint and empty here. No names, messages, credentials or contact details belong in the evidence.
5. Check every result against the rule and facts. For a retained scan, reconcile the transmitted member keys with the original observed members. A legacy observation may retain a result without the facts needed to explain it. Preserve its reported result in the base, label missing evidence `not_retained`, and do not infer missing flags from the outcome. A v1-only file remains usable at its original precision.

## Scope, time and facts

`complete` means the whole intended list was observed. `partial` means coverage is incomplete. `unavailable` means no usable list and no current facts. A complete empty scan is valid. In a folder scan, both main and archive must be complete for full coverage. Rule coverage and membership coverage are separate. A missing or ambiguous rule cannot prove an empty folder.

Times are UTC with Z. `scope_at` dates the list, `rule_at` the rule, `listed_at` each key and `observed_at` its state. `same_scan` requires common capture provenance. `separate` preserves separately dated observations. `unknown` permits no simultaneity claim. Equal timestamps alone prove nothing. Missing times cannot support a time-dependent decision. Do not assert that a person performed an action from a difference between two snapshots.

A fact has one origin and time for all state fields unless a single override per field names another source and time. Only use evidence bound to this observation. A key-only row has no observed state. For multiple conflicting pages null out each disputed field and list it in `conflicts`. Missing retained fields are null and named in `not_retained`. The two sets are disjoint. A simple null means the source did not establish the value. False and zero are observations. Store facts once per scan, never once per folder.

## Decisions for a key

Apply the first decisive row. Record all applicable reasons, including contradictions. [Decision vectors](decision-cases.json) overlay each input on defaults, replacing whole fields. Flags are the full set. References apply to this key. Each case tests the key outcome, independently of whole-folder completeness.

| Test | Result |
|---|---|
| No scope or unusable rule | Unknown for dependent decisions |
| Explicit exclusion | Excluded, even when pinned or included. Also report the contradiction |
| Unseen explicit or pinned key | Unknown, unresolved even with a historical card |
| Listed pin, then explicit inclusion | Member without requiring a card or dynamic conditions |
| No matching category | Not matched. If the category could match but is unavailable, unknown |
| A dynamic exclusion is proven | Excluded even if another condition is unknown |
| Every required test passes | Member. Otherwise unknown with the missing inputs |

Categories are alternatives. A confirmed non-bot direct dialog needs no contact split when both direct categories are selected. Bots use their own flag. Missing group metadata does not establish a category. With no categories, only explicit keys qualify. Unknown rule extensions must never be treated as an empty flag list.

* Exclude archived when archive is true.
* With exclude-read, any positive unread count, manual unread mark or unread mention suffices to pass. Exclude only on zero and two observed negatives. A mention count is not a message count.
* With exclude-muted, pass when unmuted or when an unread mention is outside the archive. A muted chat fails if either no mention or archive is proven. Otherwise report only the missing decisive inputs. This is the draft behavior to test across implementations.

`members` and `unknown` must be disjoint. Reconstruct exclusions and category misses from the rule and facts without storing another full list per folder. Omitted candidates never mean proven exclusion unless the decision can be reproduced. Unknown keys require reasons. Keep scope, rule knowledge and result completeness distinct. Dynamic completeness requires full coverage. An explicit-only list can be complete in partial scope when every referenced decision is proven. Any unresolved decision, material conflict, missing required time or unknown rule prevents completeness. A nonempty reasons list marks an incomplete result. A history reference can also be unresolved. Count sets without adding overlapping reasons.
