# Release records

[Русская версия](records.ru.md) · [Release runbook](runbook.md)

Run these commands from the repository root with Python 3.9 or later. They record evidence for release operators. Keep the raw captures and the generated records together. Use public workflow and job names and public-safe aliases for local hosts. The records omit raw API responses, credentials, runner names, release note text, and local paths.

## CI timing

Online mode uses read-only GitHub REST requests via `gh api`. Each `--run` selects attempts 1 through the given last attempt. A bare ID gets the last attempt from GitHub online or from the highest cached attempt number offline. Supply each run ID once.

```sh
python3 scripts/release/ci-timing.py \
  --repo example-owner/example-repo --run 101:2 --run 102 \
  --out records/timing
```

Offline mode makes no API calls. For each selected attempt, supply `RUN_ID-attemptN-run.json` with the raw REST attempt response and `RUN_ID-attemptN-jobs.json` with the REST jobs envelope. Capture `GET /repos/OWNER/REPO/actions/runs/RUN_ID/attempts/N` and every page of the corresponding `/jobs` endpoint. Combine the job pages in order into a single object with `jobs` and the API's `total_count`. The two example runs use `101-attempt1-run.json`, `101-attempt2-run.json`, and `102-attempt1-run.json` plus their corresponding jobs files. Use the actual release publication timestamp when supplying `--published-at`. Omit that option for a draft.

```sh
python3 scripts/release/ci-timing.py \
  --repo example-owner/example-repo --run 101:2 --run 102:1 \
  --offline captures/actions --published-at 2030-01-01T00:02:00Z \
  --out records/timing
```

### `ci-timing.json` format v1

| Key | Contents |
|---|---|
| `schema_version`, `repository` | `1` and the GitHub `owner/name`. |
| `runs` | One entry per attempt, in CLI run order and ascending attempt order. Each entry has `run_id`, `attempt`, `url`, `head_sha`, `head_branch`, `status`, `conclusion`, `created_at`, `run_started_at`, `completed_at`, `completed_at_source`, `wall_seconds`, `created_to_completion_seconds`, `executed_job_seconds`, and `jobs`. |
| `run_spans` | Entries with `run_id`, `last_attempt`, and `elapsed_seconds` from the first attempt's creation to the selected last attempt's completion, including time between attempts. |
| `publication` | Present with `--published-at`. It includes `published_at` and `attempts`. Entries have `run_id`, `attempt`, and `from_created_seconds`, `from_started_seconds`, and `from_completed_seconds`. |

Timestamps retain the API's values and carry an explicit UTC offset or `Z`. The completion source is `workflow_api` when GitHub supplies `completed_at` and `last_job` when it falls back to the latest job completion. The API can report attempt creation one second after workflow start. Wall time always uses workflow start. `executed_job_seconds` sums job activity and can exceed wall time when jobs overlap.

Every job row includes `id`, `name`, `url`, `conclusion`, `created_at`, `started_at`, `completed_at`, `duration_seconds`, `execution`, `queue_wait_seconds`, and `active_seconds_this_attempt`. Duration measures the API start-to-completion interval and is null when the start is absent.

| `execution` | Queue and activity |
|---|---|
| `ran` | Queue time is job creation to start. Active time is job start to completion. |
| `inherited` | A prior success matches the job name and execution timestamps before or at the rerun start. `original_job_id` identifies the original execution even if GitHub assigned a new ID. Queue is null and additional activity is zero. |
| `cancelled_before_runner` | A cancelled job with zero steps and no runner spends its entire creation-to-completion interval queued. Active time is zero. |
| `skipped_without_runner` | Queue is null and active time is zero. |

`ci-timing.md` presents the same attempt and job timings for review. Incomplete attempts, gaps in the selected attempt range, inconsistent timestamps, and inconsistent job counts fail the command.

## Release evidence

The evidence command reads local files in both draft and published mode. It gets the state from the release response. Run it separately for each capture and keep the output in separate directories.

```sh
repo=example-owner/example-repo
tag=v9.8.7-example.1
sha=1111111111111111111111111111111111111111

python3 scripts/release/evidence.py \
  --repo "$repo" --tag "$tag" --sha "$sha" \
  --assets captures/assets --release captures/draft.json --notes captures/notes.md \
  --out records/draft

python3 scripts/release/evidence.py \
  --repo "$repo" --tag "$tag" --sha "$sha" \
  --assets captures/assets --release captures/published.json --notes captures/notes.md \
  --refs captures/refs.txt --technical-ref refs/heads/example-release-ci \
  --timing records/timing/ci-timing.json --downloads captures/downloads \
  --checks captures/checks.json --ci-zip captures/candidates.zip \
  --out records/published

(cd records/published && sha256sum --check RELEASE-EVIDENCE.sha256)
```

- `--assets` contains exactly four regular archives and their four `.sha256` sidecars. Filenames are `tgsh-open-TAG-linux-amd64.tar.gz`, `tgsh-open-TAG-windows-amd64.zip`, `tgsh-open-TAG-darwin-amd64.tar.gz`, and `tgsh-open-TAG-darwin-arm64.tar.gz`, with the full tag in place of `TAG`. Each sidecar has one GNU SHA-256 line with the digest and matching archive basename.
- `--release` is a GitHub REST release object. Its tag, target, URL, notes body, draft flag, publication timestamp, and eight uploaded assets must agree with the inputs. The command checks each REST asset's SHA-256 digest and byte size. The notes must match after normalizing CRLF and trimming outer whitespace. The notes digest covers the exact supplied bytes.
- `--refs` accepts the SHA and ref columns of a saved `git ls-remote` response. Preserve both `refs/tags/TAG` and `refs/tags/TAG^{}` for an annotated tag. The peeled SHA must match `--sha`. If a draft capture predates the tag, both lines can be absent. A historical branch target such as `main` requires a matching `refs/heads/main` line. The record reports this as branch verification.
- `--technical-ref` selects a full `refs/heads/...` name from that capture. Its SHA can differ from `--sha`. Attempts in `--timing` must match the source or selected technical SHA. When the timing contains a publication timestamp, it must agree with the published response.
- `--downloads` points to a separate directory containing the same eight files. The check compares names, sizes, and digests. The download method and access level remain unverified.
- `--ci-zip` checks the same eight files inside their platform directories, for example `linux-amd64/tgsh-open-TAG-linux-amd64.tar.gz`. The Windows installer baseline under `windows-amd64-baseline/` is excluded from release assets. This comparison checks the supplied ZIP bytes and leaves its association with a specific run unverified.
- `--checks` takes the source SHA, tag, and per-host check results. Use aliases and check names of up to 64 ASCII letters, digits, dots, underscores or hyphens, beginning with a letter or digit. Accepted results are `pass`, `fail`, and `skipped`. Omission or a single host yields a partial record.

```json
{
  "tag": "v9.8.7-example.1",
  "source_sha": "1111111111111111111111111111111111111111",
  "hosts": {
    "host-a": {"reproducibility": "pass", "native-linux": "pass"},
    "host-b": {"reproducibility": "pass", "native-linux": "skipped"}
  }
}
```

### `RELEASE-EVIDENCE.json` format v1

| Key | Contents |
|---|---|
| `schema_version`, `repository`, `tag`, `source_sha` | Version `1` and release identity. |
| `tag_ref`, `annotated_tag_object`, `technical_ref` | Full tag name, verified tag object SHA or null, and an object with `ref` and `sha` or null. |
| `release` | REST `id`, `url`, `state` (`draft` or `published`), `draft`, `prerelease`, `target_commitish`, `target_verified_by` (`sha` or `branch_ref`), and `published_at` (null for a draft). |
| `notes_sha256`, `assets` | Exact notes digest and a mapping from the eight basenames to objects with `sha256` and `bytes`. |
| `timing` | Null or an object with the supplied timing file's `sha256` and `runs`. Each attempt summary includes identity, head SHA, source and/or technical `roles`, URL, status, conclusion, timestamps, and durations. Keep `ci-timing.json` for job details and publication intervals. |
| `checks` | `local_sidecars` and `rest_assets` report `verified`. For `rest_notes`, exact bytes give `verified`, whitespace-only differences give `normalized`. Publication requires exact notes. `downloaded_assets` is `verified` or `unavailable`. `ci_zip` contains its `sha256` and `bytes` or is null. `local_hosts` retains reported outcomes. |
| `limitations` | The scope of the record and evidence that was unavailable or operator-reported. |

When the two branches point to the same SHA, `head_branch` distinguishes a run on `main` from the branch supplied through `--technical-ref`. Without a branch match the role stays unknown. Historical runs on different SHAs retain commit-based attribution. Save the draft timing separately. Use `--published-at` only for the final report after publication.

`RELEASE-EVIDENCE.sha256` covers the exact JSON bytes. `REPORT.md` summarizes the release state, assets, CI attempts, checks, and limitations. Supplied evidence that disagrees with the release identity or asset bytes fails generation. Hosted CI gates, package verification, and release authorization are separate runbook steps.

Run the local tests with `python3 -m unittest discover -s scripts/release -p 'test_*.py'`.
