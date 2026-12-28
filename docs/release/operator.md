# tgsh-open release operator

Part of the [release runbook](runbook.md) · [Русская версия](operator.ru.md)

Run from the root of a clean checkout at the full, reviewed commit SHA. Keep approvals, notes, build output, and downloaded evidence outside the checkout. The live commands use GitHub.com. Ref checks require `origin` to identify the selected repository. Git and the authenticated GitHub CLI must have access appropriate to the operation. Anonymous verification uses direct HTTPS. The optional local stock build has the same prerequisites as the [release builder](README.md#build-the-candidate-offline).

Set the values below from the review record. Run `python3 scripts/release/release.py --help` or `python3 scripts/release/release.py COMMAND --help` for the CLI contract.

```bash
repo='<owner>/tgsh-open'
tag='<reviewed version tag>'
sha='<full reviewed commit SHA>'
work='<existing directory outside the checkout>'
notes="$work/release.md"
stage="$work/stage"
assets="$stage/assets"
release_op() { local cmd="$1"; shift; python3 scripts/release/release.py "$cmd" --repo "$repo" --tag "$tag" --sha "$sha" "$@"; }

release_op preflight --notes "$notes"
release_op build --output "$stage"
release_op build --output "$stage" --apply
release_op preflight --notes "$notes" --assets "$assets"
```

Every mutation command without `--apply` is a local preview. `preflight` checks the checkout and existing local refs and prints reviewed hashes when notes or assets are supplied. `prepare-refs` creates the local annotated tag and `ci/check-$tag` at the reviewed SHA. Existing refs must match. `build` invokes `stage-tag.sh` in a temporary clone with a disposable tag and the stock builder for Linux amd64, Windows amd64, macOS arm64, and macOS amd64. Use a fresh output directory. You can also supply separately reviewed stock files in the same flat layout. The asset directory must contain exactly four archives and their four original `.sha256` files.

Approval files record the owner’s decision for the operator. They do not authenticate the owner. Check them against the original authorization. Use a separate clean clone without custom Git hooks.

## Draft and review

```bash
release_op create-draft --notes "$notes" --apply
release_id='<draft release ID from the command, independently reviewed>'
release_op upload --release-id "$release_id" --notes "$notes" --assets "$assets" --apply
release_op check-draft --release-id "$release_id" --notes "$notes" --assets "$assets"
```

The draft can be created before the public tag exists. The creation request sets `target_commitish` to the full reviewed SHA and sets the title to `tgsh-open $tag`. An existing release for the tag requires inspection. Upload uses the reviewed draft ID and only creates missing assets. Existing assets must pass metadata and byte checks before an upload resumes.

The draft gate checks the release ID, tag, title, raw notes body, target commitish, draft and prerelease flags, and unpublished state. Notes are UTF-8 and are sent as the JSON string body. Every character is compared, including line endings, spaces, and any final newline. The gate requires eight distinct uploaded assets with exact names, sizes, and GitHub `sha256:` digests. It downloads and compares every file against the reviewed bytes. Each checksum must be the builder's SHA-256 line for its exact archive basename.

## Public refs and hosted CI

Obtain explicit repository-owner approval to create the public tag and temporary branch and dispatch CI for this tag and SHA. Store the owner's approval as JSON with exactly these fields. The file records the owner's authorization. Its provenance must be verified by the operator.

```json
{"scope":"public-refs","repo":"<owner>/tgsh-open","tag":"<reviewed tag>","sha":"<reviewed full SHA>"}
```

```bash
release_op prepare-refs --apply
release_op push-refs --approval "$work/owner-public-refs.json"
release_op push-refs --approval "$work/owner-public-refs.json" --apply
release_op check-refs
release_op dispatch --approval "$work/owner-public-refs.json" --apply
run_id='<resulting Actions run ID>'
attempt='<exact run attempt>'
release_op check-ci --run-id "$run_id" --attempt "$attempt" --assets "$assets"
```

The push is atomic and create-only. It uses a Git pre-push check on the advertised old refs. The ref gate requires the public annotated tag to peel directly to the reviewed SHA and the technical branch and remote `main` to equal that SHA. The dispatch runs `.github/workflows/release-candidates.yml` from the technical branch with `release_tag` and `expected_sha` set to the reviewed values.

The CI gate uses GitHub REST metadata for the chosen run's current attempt. It requires successful completion, the selected repository and head repository, the expected workflow path, `workflow_dispatch`, and the exact technical branch and head SHA. Verify the run ID and attempt in Actions. The five successful jobs must belong to that attempt and use the GitHub Actions hosted runner group. All five must have passed **Require the reviewed source and release tag**.

- The Ubuntu build must pass **Validate release dispatch**, **Run Python release tests**, **Check injected FloodWait and repair scenarios**, **Run Go tests**, **Build all four candidates offline**, **Build Windows installer baseline offline**, **Check packaged CLI scenarios**, and **Transfer candidates within this run**.
- Native **Check packaged candidate** must pass on Ubuntu 24.04 for Linux amd64, Windows 2025 for Windows amd64, macOS 15 for arm64, and macOS 15 Intel for amd64. Windows must also pass **Require Windows ACL and installer tests**.
- The unexpired `candidates-<attempt>` artifact must belong to that run, repository, branch, and SHA. Its downloaded ZIP size and SHA-256 digest must match GitHub metadata. The ZIP must contain the eight stock files in their target directories and the Windows baseline ZIP and checksum in `windows-amd64-baseline/`. The gate compares the stock files byte for byte and validates the baseline checksum.

A full rerun qualifies when all five jobs and the artifact can be attributed to its exact attempt. When a partial rerun leaves evidence from prior attempts, dispatch a fresh run and review its ID. Run the publication gate while the verified artifact is available.

## Separate publication approval

After reviewing the draft ID, obtain separate explicit repository-owner approval to publish that release for the same tag and SHA. Store it separately. The `release_id` value must be a JSON integer.

The value `123` is an example. Use the numeric draft ID from the owner’s approval.

```json
{"scope":"publish","repo":"<owner>/tgsh-open","tag":"<reviewed tag>","sha":"<reviewed full SHA>","release_id":123}
```

Replace the placeholder before using the approval file.

```bash
release_op publish --release-id "$release_id" --notes "$notes" --assets "$assets" \
  --run-id "$run_id" --attempt "$attempt" --approval "$work/owner-publish.json"
release_op publish --release-id "$release_id" --notes "$notes" --assets "$assets" \
  --run-id "$run_id" --attempt "$attempt" --approval "$work/owner-publish.json" --apply
```

The first invocation previews locally. The applied invocation re-reads the live public refs, approved draft, all eight draft downloads, and hosted CI for the selected attempt before PATCHing that existing release with `draft=false`, `prerelease=true`, and `make_latest=false`. It rechecks the refs and verifies the published page, release metadata, and all eight downloads independently of GitHub CLI authentication.

## Interrupted operations

Keep one operator in control of the draft, refs, and Actions run during this sequence. After an interrupted operation, re-read GitHub state before making another write.

- After draft creation, look up the tag in Releases and recover the existing draft ID. Review its identity, notes, SHA, and state. If upload was interrupted, invoke `upload` after inspecting the draft. It verifies the existing subset and resumes missing assets. An unexpected asset, conflicting digest, or incomplete server-side asset stops the operation.
- After a ref push, use `check-refs` and inspect the advertised public refs if it fails. The push can create a missing ref when the other already equals the prepared local ref. Conflicting refs require owner review.
- After dispatch, inspect Actions for the workflow on the technical branch and reviewed SHA before issuing another dispatch.
- After publish, inspect the release by its reviewed ID. If it is published, rerun the independent anonymous check below. If it is still a draft, re-run the full publication gate with current owner approval and verified CI. A failed gate leaves any already accepted writes in place. The CLI has no overwrite, deletion, or rollback action.

```bash
release_op verify-public --release-id "$release_id" --notes "$notes" --assets "$assets" --save-to "$work/public"
```

`--save-to` creates a new directory. The operator writes `release.json` only after all eight downloads match. Keep incomplete attempts separate and retry in a new directory.

## Offline replay

Replay uses local files only and works without a checkout. Replace the script path in the wrapper when running from another directory. Supply the saved GitHub REST release response and a separate directory of the eight downloaded assets. Omit `--published` to replay a draft.

```bash
release_op replay --release-id "$release_id" --notes "$notes" --assets "$assets" \
  --response "$work/public/release.json" --downloaded "$work/public/downloaded" --published
release_op replay --release-id "$release_id" --notes "$notes" --assets "$assets" \
  --response "$work/public/release.json" --downloaded "$work/public/downloaded" --published \
  --ci-dir "$work/ci" --run-id "$run_id" --attempt "$attempt"
```

For CI replay, save the unmodified REST responses as `run.json` from `actions/runs/RUN_ID`, `jobs.json` from `actions/runs/RUN_ID/attempts/ATTEMPT/jobs?per_page=100`, and `artifacts.json` from `actions/runs/RUN_ID/artifacts?per_page=100` under `repos/OWNER/tgsh-open/`. Save the exact archive from `actions/artifacts/ARTIFACT_ID/zip` as `candidates.zip`. Replay verifies consistency against the reviewed inputs. Use the live gates for publication authorization and anonymous access.

```bash
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/release -p 'test_*.py'
```
