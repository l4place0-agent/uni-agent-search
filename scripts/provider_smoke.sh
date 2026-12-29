#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
  offline) live=false; export UAS_SMOKE_PROVIDERS=both ;;
  live) live=true ;;
  *) echo 'Usage: bash scripts/provider_smoke.sh offline|live' >&2; exit 2 ;;
esac

report=$(mktemp)
trap 'rm -f "$report"' EXIT
status=0
UAS_SMOKE_REPORT="$report" go test -tags=provider_smoke -run '^TestProviderSmokeJob$' \
  -v -count=1 -timeout=60s ./internal/app -args "-uas.live=$live" || status=$?

# go test exits successfully if the named test no longer exists.
if [[ ! -s "$report" ]]; then
  echo 'Missing provider smoke report' >&2
  exit 1
fi
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  cat "$report" >> "$GITHUB_STEP_SUMMARY"
fi
exit "$status"
