# Releasing a tgsh-open candidate

**English** · [Русский](runbook.ru.md) · [Package guide](README.md)

Use one reviewed commit, one new version tag and one private evidence directory outside the checkout. The release operator runs these steps manually. CI has read-only repository access. This checklist covers public stock packages only. Keep publisher credentials, Telegram sessions, personal archives, private URLs and logs out of the release.

## 1. Freeze and test the source

- [ ] Record the repository, full commit SHA, proposed version and previous release. Check the remote default branch and the local checkout against the approved SHA. Reject a dirty tree, moved source, existing release tag or conflicting technical branch. Keep released tags and assets immutable.
- [ ] Review the change list, license inventory, public documentation and RU/EN notes. Specify supported platforms, known limitations and which online paths were actually tested. Use synthetic data for offline tests.
- [ ] Prepare two independent Linux x64 build hosts. Use Git, Bash, the exact Go version in `scripts/release/go-version`, matching GNU tools, Python 3 and the dependencies in the [build guide](README.md#build-the-candidate-offline). Populate the Go module cache from the reviewed checkout before disabling external network access. Keep the results on a local executable filesystem.
- [ ] Run the following in a clean checkout on **each** host. Choose a fresh output directory under an existing parent. Preserve the logs, including failures.

```bash
set -euo pipefail
export GOTOOLCHAIN=local GOENV=off GOWORK=off CGO_ENABLED=0
test "$(go env GOVERSION)" = "go$(cat scripts/release/go-version)"
sha=$(git rev-parse --verify HEAD)
test "$sha" = "${EXPECTED_SHA:?set the approved full SHA}"
export GOPROXY=off GOSUMDB=off PYTHONDONTWRITEBYTECODE=1
python3 -B -m unittest discover -s scripts/release -p 'test_*.py'
bash scripts/release/clean-candidate.sh "$sha" "${RESULTS:?new absolute path}"
(cd "$RESULTS" && sha256sum --strict -c SHA256SUMS)
```

- [ ] Check the full Go suite, uncached targeted tests and both builds of all four platforms. Compare the final manifests across hosts. Investigate every difference, including the packaged verifier. Compare like versions only. A `commit-…` binary embeds a different version from a tagged binary.
- [ ] Check the actual Linux executable in an isolated profile. Verify saved archive observations, planning, execution without work, repeat planning, recovery refusals, replay, assignment progress, contention and cancellation. Injected Go tests exercise recovery and FloodWait. They provide no evidence of live Telegram access.
- [ ] Run the commit-mode workflow without version inputs. Save the run ID, attempts, per-platform hashes and Actions artifact before its one-day expiry. Check native startup on Linux x64, Windows x64, macOS Apple silicon and macOS Intel. Record any job that never acquired a runner.

To rerun the Linux check independently, set `version=commit-$EXPECTED_SHA` or the exact tag and point `ARCHIVE` at the trusted package. Without a prepared synthetic fixture the helper generates one offline from the Go test.

```bash
python3 -B scripts/release/accept-cli.py --archive --expected-version "$version" "$ARCHIVE"
```

## 2. Stage versioned packages

- [ ] Follow the [operator commands](operator.md). Preview the exact tag, commit, asset names and repository. On each of the same two hosts choose a new directory outside the checkout. The command below uses a tag in a disposable local clone. It never writes a tag in the operator's repository. Use a proposed version, the same reviewed SHA and the same offline environment as above.

```bash
bash scripts/release/stage-tag.sh "${TAG:?proposed version}" "$EXPECTED_SHA" "${STAGE:?new absolute path}"
(cd "$STAGE/assets" && sha256sum --strict -c ../SHA256SUMS)
```

- [ ] Copy the two sets of manifests and packages to separate private directories for comparison. With `A` and `B` pointing to the two stage directories, run

```bash
cmp "$A/SHA256SUMS" "$B/SHA256SUMS"
diff -qr "$A/assets" "$B/assets"
```
- [ ] The manifest covers four archives and four checksum files. Stop on any difference. Verify the target, version, provenance, internal checksums and license coverage using the [archive verifier](README.md#verify-the-exact-archive-locally). A cross-platform package inspection does not execute the foreign binary.
- [ ] Check the Linux CLI results for the versioned binary in `logs/e2e.log`. Run the package's `verify.sh` without Go on a clean host with a matching SQLite CLI and library. Test backup with WAL, migration on a copy, restoration, fresh install, upgrade from the previous real version and rollback. Compare extracted attachment bytes. Preserve the original data.
- [ ] Review the draft, its ID and both languages. Include exactly four archives and their four `.sha256` files. Exclude the Windows installer baseline, logs and private builds. Verify the draft against the reviewed files. Record [timings and evidence](records.md).

## 3. Check public refs and native builds

- [ ] **Wait for explicit owner approval for public refs.** Record the scope, repository, version and SHA. A local rehearsal or draft grants no permission to push. Preview the changes, then use the scoped operator command. Verify the annotated tag object and peeled SHA, technical ref and unchanged default branch on the remote. Never force-push or replace a tag.
- [ ] Dispatch the read-only workflow with both `release_tag` and `expected_sha`. Check the run ID, workflow, branch, revision and tag guard. Require all five jobs to pass, including the four native archive checks and the mandatory Windows ACL and installer step. Compare the eight files from the hosted artifact to the approved draft. The installer baseline stays internal.
- [ ] Stop on a failed, cancelled, missing or skipped mandatory check. Save the attempt and identify the cause. An infrastructure retry must keep the same reviewed inputs. Count reused jobs once in timing reports. For publication require a single fresh attempt containing the build, its artifact and all four native checks. If only failed jobs were retried, rerun all jobs before publication. If source or packages change, restart review and use a new version for an already public tag.

## 4. Publish and verify

- [ ] **Wait for explicit owner approval to publish this draft.** Recheck the release ID, tag, SHA, notes, eight asset digests, remote refs and successful versioned CI. Keep the technical branch until its removal is separately agreed.
- [ ] Preview the publication, then publish the same draft as a prerelease with `make_latest=false`. If the request times out, inspect the release by ID before attempting any further write.
- [ ] Open the public release URL without credentials. Download all eight files anonymously. Check each checksum and compare the bytes with the reviewed files. Confirm the default branch and earlier releases are unchanged. Report any mismatch immediately and preserve the files for diagnosis.
- [ ] Save the final JSON, checksum, human report, attempt timing and publication time. Link the release, commit, tag and CI runs. Archive evidence privately. Share only the reviewed public notes and assets.
