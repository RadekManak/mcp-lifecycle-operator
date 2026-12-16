#!/usr/bin/env bash
# Fixture controls for the custom CEL checks: a positive control that must
# fire and negative controls that must stay silent, run through the pinned
# kube-linter.
#
# Adapted from the rhai-kube-linter skill to exercise all three baseline checks.
# Usage: bash test/kube-linter/custom-checks.sh [config]
#
# Defaults to the repository's kube-linter configuration.
#
# A control asserts more than the finding count. A positive control that
# stays silent is a control failure, not evidence the check does not
# fire: it must exit non-zero with the expected check name and count.
# And "no valid objects found" voids the control outright - a fixture
# label like `app: y` parses as a YAML 1.1 boolean, the object is
# silently dropped at decode, and the check appears not to fire. The
# scalar scan below rejects that fixture class.
#
# Requires go; downloads the pinned kube-linter on first use.
set -euo pipefail

fixtures="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
config="${1:-$fixtures/../../.kube-linter.yaml}"
version="v0.8.3"

[ -f "$config" ] || { printf 'config not found: %s\n' "$config" >&2; exit 2; }

out='' status=0
run() { # fixture: lint it; combined output in $out, exit status in $status
  out="$(env GOFLAGS= GOWORK=off GOTOOLCHAIN=auto go run "golang.stackrox.io/kube-linter/cmd/kube-linter@$version" lint \
    --config "$config" --fail-if-no-objects-found --fail-on-invalid-resource \
    --format plain "$1" 2>&1)" && status=0 || status=$?
}

failures=0
boolean_like_scalars='(y|Y|n|N|yes|Yes|YES|no|No|NO|on|On|ON|off|Off|OFF)'
assert() { # check expected-count fixture
  local check="$1" expected="$2" fixture="$3" count
  local label="${fixture##*/}"
  if grep -Eq ":[[:space:]]*${boolean_like_scalars}([[:space:]]+#.*)?\$" "$fixture"; then
    printf 'FAIL %s: fixture has an unquoted YAML 1.1 boolean-like scalar (y/n/yes/no/on/off); quote it or pick another value - the object is silently dropped at decode and the control is void\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  run "$fixture"
  if grep -qF '(check: failed-to-load-object,' <<<"$out"; then
    printf 'FAIL %s: fixture contains an invalid Kubernetes object\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  if grep -qF 'no valid objects found' <<<"$out"; then
    printf 'FAIL %s: no valid objects found - the fixture decoded to nothing; fix the fixture, the control is void\n' "$label" >&2
    failures=$((failures + 1))
    return
  fi
  count="$(grep -cF "check: $check" <<<"$out" || true)"
  if [ "$status" -gt 1 ]; then
    printf 'FAIL %s: kube-linter exited %s (operational failure)\n' "$label" "$status" >&2
    failures=$((failures + 1))
  elif [ "$expected" -gt 0 ]; then
    # Positive control: the linter must exit 1 (findings) with the
    # expected check name and count.
    if [ "$status" -ne 1 ]; then
      printf 'FAIL %s: positive control exited %s, expected 1 - silence on a positive control is a control failure, not evidence\n' "$label" "$status" >&2
      failures=$((failures + 1))
    elif [ "$count" -eq "$expected" ]; then
      printf 'PASS %s: %s finding(s)\n' "$label" "$count"
    else
      printf 'FAIL %s: %s finding(s), expected %s\n' "$label" "$count" "$expected" >&2
      failures=$((failures + 1))
    fi
  elif [ "$status" -eq 0 ] && [ "$count" -eq 0 ]; then
    printf 'PASS %s: silent\n' "$label"
  else
    printf 'FAIL %s: negative control exited %s with %s finding(s)\n' "$label" "$status" "$count" >&2
    failures=$((failures + 1))
  fi
}

for check in no-system-group-binding sa-subject-namespace sa-subject-exists; do
  assert "$check" 1 "$fixtures/$check-positive.yaml"
  assert "$check" 0 "$fixtures/$check-negative.yaml"
done

exit "$failures"
