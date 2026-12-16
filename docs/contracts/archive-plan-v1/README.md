# Planning a channel archive offline

[Русский](README.ru.md)

**Draft for implementers.** No new command is required to read these fixtures. Use [the schema](plan.schema.json) with JSON Schema 2020-12 and format checks. Examples use invented inputs.

- [Missing days](gaps.json) shows a request for April 5–16 with April 10–15 verified. Read April 5–9 and 16. The expected attachment set is still open.
- [Complete](satisfied.json) adds the two proofs and a complete inventory of files. No work remains.
- [Missing file](missing-file.json) keeps the same history proof. Only the document needs fetching.
- [Refusal](refused.json) reveals no protected details.

## Meaning

Use one verified owner, one local account binding, a typed numeric channel ID and its main feed. Positive decimal IDs must fit signed 64 bits. Reject duplicate JSON keys, invalid intervals, inconsistent evidence and unsupported versions. Local read denial takes precedence over returning details. Plans use one consistent local snapshot without Telegram, session discovery, reservations or data writes. An action is a proposal. Execution must recheck authority and current state.

Both local dates are inclusive. Convert each local midnight separately in the IANA zone. All instants use UTC Z and all windows exclude the end. Use the fixed as_of for eligibility. Skip nonexistent dates and withhold proof for unfinished days. Merge only overlapping or adjacent confirmed ranges of the same scope and required quality. Clip to the request. Return sorted disjoint covered ranges and their exact complement as gaps. Account for gaps narrower than a day. Never infer proof from row counts, a receipt alone or an ID range.

Evidence IDs are local opaque references. Retain the method, time, interval, quality and import state. Require usable data plus independent proof for proven or empty. A declared import, an own-messages-only filter and an unsettled attempt differ. An interruption leaves earlier proof intact. The overall history is complete only with full proof, partial for verified restrictions or a proven subset, otherwise unknown. A truncated display never limits the calculation. When more is true the caller must retrieve all detail pages for the same snapshot before treating the details as exhaustive. The first implementation may return just one complete page.

Return one file summary for each requested type. Count each expected item once by observation and attachment key within the verified scope. Distinguish missing bytes, corruption, unverified data and confirmed unavailability. Bind retrieval to an opaque local reference. No credentials, names, message bodies or private filesystem paths. A missing catalog is different from a catalog containing zero items.

## Decisions and vectors

Only satisfied means that all requested history and files are proven. In repeat mode reused can suppress an identical completed operation without proving completeness. Compare owner, account, peer, dates, feed, filters, file types and the continued usability of the result. In strict mode require evidence even when prior_equivalent is true. Work proposes reads or file retrieval. Verify calls for additional evidence or reconciliation. Wait indicates a temporary condition. Blocked means there is no permitted next operation. Refused withholds the report. An empty action list alone conveys no guarantee.

In [cases](cases.json) overlay input on defaults by whole fields. The default has one verified document, complete proof and no prior matching operation. Attachments are independently tested. A video request adds an unsupported type. Mismatching evidence is irrelevant, while a mismatching requested owner is a refusal. Imported means a successful receipt without independent proof. For nine_adjacent use one independent proof per day. For overlap the numbered endpoints are inclusive January days. Check all specified expectations. Extra details can vary. Compare the same decision on the same proof, allowing each implementation to group operations differently. Production implementations must report unavailable evidence honestly.

Each case requests a document by default. In repeat-lost-file the receipt matches but the document is missing. Check the owner, message, observation and attachment together. A lost or damaged result invalidates prior_equivalent even with unchanged filters and a matching file ID. Assert the fixture's singular reason against reason for refusals and against membership in reasons for skipped dates.
