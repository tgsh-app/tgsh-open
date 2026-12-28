#!/usr/bin/env bash
set -euo pipefail
export GOPROXY=off GOSUMDB=off GONOPROXY=none GOVCS='*:off' GOAUTH=off
# These tests inject Telegram responses in Go. The packaged CLI uses local data only.
log=$(mktemp)
trap 'rm -f -- "$log"' EXIT
require_tests() {
  local package=$1 pattern test_name
  shift
  pattern=$(IFS='|'; printf '%s' "$*")
  go test -mod=readonly -count=1 -v -run "^($pattern)$" "$package" | tee "$log"
  for test_name in "$@"; do
    grep -q -E "^--- PASS: $test_name \(" "$log" ||
      { printf 'Required test did not pass: %s\n' "$test_name" >&2; return 1; }
  done
}
require_tests ./cmd/tgsh-open TestArchiveRecover TestAssignmentCLIRetainsUpdateReportOnFlood
require_tests ./internal/archivefetch TestRecoverScenarios TestTypedUpdateStopsOnFloodWaitAndResumes \
  TestFolderUpdateStopsOnFloodWaitWithoutRetry
require_tests ./internal/assignment TestContinueFloodWaitPreservesPublishedHistory
