# Checking folder inputs and explicit lists

[Русский](README.ru.md)

The [examples](cases.json) test adapters before they encode [v2 evidence](../folder-evidence-v2/README.md) and readers that compare two observations. These synthetic test inputs are separate from the CLI formats. No new fields are permitted in v1 or v2. Keep the existing v2 decision cases.

## Single input

Overlay each input on defaults, replacing whole fields. The candidate is a listed broadcast. Category flags select candidates, while exclude contains separate dynamic filters. Normalize channels and broadcasts to one broadcast selector before encoding. Conflicting values in either order are ambiguous. Ignore only the known rendering flag noTitleAnimations. Unknown extensions and an opaque digest stay unknown.

Fresh facts must belong to the selected scan. Prior data keeps its original date and cannot fill gaps. Missing fields mean unknown. Accept nonnegative integer message counts only. Three unread mentions can establish unread status, but the message count stays unknown. Excluding read items requires zero messages, no mark and zero mentions from one observation. For muted items a mention only overrides muting outside the archive. Check every supplied expectation. Omitted expectations are unconstrained.

## Two inputs

Apply pair_defaults independently to each side. Times are left_at and right_at. Typed keys include their namespace. Use a single verified owner and corresponding folder. A rejection releases no protected detail. An unavailable scan has no current evidence. An unmapped key has no verified counterpart.

explicit_equal compares resolved explicit member sets under a static rule, after exclusions. full_equal additionally requires complete scans, full mapping and no unknown relevant decisions. Both values are tri-state. Null withholds a verdict. A missing unrelated key can leave explicit equality intact. Dynamic cases here have no evidence for the dynamic part. Pin order is a separate rule property. Keep both timestamps even for equal sets. These assertions compare observations and imply no user action.

A v2 producer may prove a static list locally despite an incomplete scan. Preserve that finding. The two-file full_equal check adds the requirement of two complete scans.
