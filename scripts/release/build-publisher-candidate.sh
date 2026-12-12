#!/usr/bin/env bash
set +x
set -euo pipefail

exec bash "$(dirname -- "${BASH_SOURCE[0]}")/build-linux-amd64.sh" --private-publisher "$@"
