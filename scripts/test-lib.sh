# shellcheck shell=bash

TMP_ROOT="$(mktemp -d)"
cleanup() {
  rm -rf "$TMP_ROOT"
}
trap cleanup EXIT

TESTS_RUN=0
TESTS_FAILED=0

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  TESTS_FAILED=$((TESTS_FAILED + 1))
}

pass() {
  printf 'PASS: %s\n' "$1"
}

run_test() {
  local name="$1"
  shift
  TESTS_RUN=$((TESTS_RUN + 1))
  local case_dir="${TMP_ROOT}/case_${TESTS_RUN}"
  mkdir -p "$case_dir"
  local rc=0
  set +e
  (
    set -Eeuo pipefail
    trap 'printf "  command failed (exit %d) at line %d: %s\n" "$?" "$LINENO" "$BASH_COMMAND" >&2' ERR
    "$@" "$case_dir"
  )
  rc=$?
  set -e
  if (( rc == 0 )); then
    pass "$name"
  else
    fail "$name"
  fi
}

_selftest_nonzero_followed_by_pass() {
  grep -q '^expected$' <<< "actual"
  true
}

test_runner_enforces_errexit_in_subshell() {
  local dir="$1"
  local selftest_tmp="${dir}/selftest_tmp"
  local selftest_out="${dir}/selftest.out"
  mkdir -p "$selftest_tmp"
  TMP_ROOT="$selftest_tmp"
  local TESTS_RUN=0
  local TESTS_FAILED=0
  run_test "selftest non-zero followed by pass" _selftest_nonzero_followed_by_pass >"$selftest_out" 2>&1
  printf 'SELFTEST_SUMMARY:%d:%d\n' "$TESTS_RUN" "$TESTS_FAILED" >>"$selftest_out"
  grep -q '^FAIL: selftest non-zero followed by pass$' "$selftest_out"
  grep -q 'command failed (exit 1) at line [0-9]\+: grep -q' "$selftest_out"
  grep -q '^SELFTEST_SUMMARY:1:1$' "$selftest_out"
}

finish_tests() {
  printf '\nResults: %d run, %d failed\n' "$TESTS_RUN" "$TESTS_FAILED"
  if (( TESTS_FAILED > 0 )); then
    exit 1
  fi
}
