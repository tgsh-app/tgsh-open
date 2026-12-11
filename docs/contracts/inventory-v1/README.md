# Inventory v1

**English** · [Русский](README.ru.md)

Each UTF-8 file records one collection run for a single Telegram session. The [JSON Schema](schema.json) and the rules below define the format. The collector, offline commands, and importer use the same files directly. The format excludes the target profile name, application credentials, session data, and message text.

## Observation

- `format` is `inventory`, `version` is the number `1`, and `source` is `gotd`. An unknown version or field, or a value of the wrong type, is a format error in v1. The importer rejects the entire invalid file before changing the database.
- `owner_user_id` is the ID obtained from the same authorized session that was used to read the chats. All IDs are decimal strings with no sign or leading zeros, between 1 and 9223372036854775807. Numeric values are read without rounding. The file records what the collector observed. Cryptographic proof of identity is outside the format.
- `started_at` and `finished_at` are RFC 3339 UTC timestamps ending in Z. The start must be at or before the finish. Both lists cover this observation window. `folders.main` corresponds to Telegram folder 0 and `folders.archive` to folder 1.
- Each folder has `status`, `count`, and `dialogs`. `count` equals the length of the array. `complete` means the collector reached the end of the list successfully. `partial` requires a machine-readable `reason` of `limit`, `read_error`, `not_started`, or `inconsistent`. A `not_started` folder has an empty array. A successfully read empty folder also has an empty array. An interrupted run may still return valid JSON with the rows already read and a partial status. The outcome is unknown if the run returns no valid JSON.
- Each row is identified by `(peer_type, peer_id)`. The ID namespaces are `user`, `chat` for basic groups, and `channel` for channels and supergroups. The required `kind` refines the type. A `user` can be `dm`, `bot`, or `unknown`. A `chat` can be `group` or `unknown`. A `channel` can be `broadcast`, `supergroup`, or `unknown`. Rows can be compared by key even when the subtype is unknown.
- Optional fields capture observed values for `title`, `username` without @, `unread`, `pinned`, `muted`, and `forbidden`. An omitted field means its value is unknown. The importer preserves any previously known value. A row's folder is determined by the array that contains it. Listing a chat establishes visibility. Rights and membership require separate evidence.
- A key is unique within each folder. If a key appears in both folders, the collector retains both rows and marks at least one folder `partial`, with reason `inconsistent` when a move was detected. Two `complete` folders that share a key violate the format. Offline comparison counts unique keys and reports conflicts and completeness. A full run requires two `complete` folders with consistent placement.

## Reading and importing

Case-insensitive title search and exact ID search read a local file. Comparing two accounts requires different `owner_user_id` values and returns shared keys and keys exclusive to each file. Names and folders can differ. The report shows each owner, collection time, and completeness. When a file is partial, a missing key describes only the saved observation.

The importer takes the destination profile separately and checks the expected owner before writing. Binding a profile to a new owner requires an explicit action. Importing the same file again gives the same result. To order runs for one owner, compare `finished_at` as a UTC instant. A stale run, a partial run, or conflicting results with the same finish time leave the last confirmed full list in place. If there has been no full run, the reader reports that state. It shows partial attempts separately. Publishing a full list is atomic for the selected profile.

## Sample files

| File | Expected result |
| --- | --- |
| [A, complete](examples/a-complete.json) | Owner 101. Two chats in the main list and one in the archive. |
| [B, complete](examples/b-complete.json) | Owner 202. A and B have one key in common, `channel:1000123456`, with different names and folders. Each file has two exclusive keys. Groups with the same title have different IDs. The number 733 also appears in another ID namespace. |
| [A, archive read interrupted](examples/a-partial.json) | A later run for owner 101. The main list was read and the archive is `partial/read_error`. When imported after the complete A file, the current list still has three keys. The partial attempt's time and reason are available separately. B's data stays as it was. |
