#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
VERIFY_SH="${repo_root}/scripts/verify-e2e.sh"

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

make_stubs() {
  local dir="$1"
  local stubs="${dir}/stubs"
  mkdir -p "$stubs"

  cat > "${stubs}/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [[ -n "${STUB_GIT_LOG:-}" ]]; then
  printf '%s\n' "$*" >> "$STUB_GIT_LOG"
fi

if [[ "${1:-}" == "-C" ]]; then
  shift 2
fi

case "${1:-}" in
  clone)
    target="${*: -1}"
    mkdir -p "${target}/.git"
    exit 0
    ;;
  rev-parse)
    if [[ "${2:-}" == "--short" ]]; then
      echo "abcdef1"
    else
      echo "abcdef1234567890abcdef1234567890abcdef12"
    fi
    exit 0
    ;;
  fetch)
    exit 0
    ;;
  push)
    case "${STUB_GIT_PUSH_MODE:-reject_403}" in
      reject_403)
        echo "remote: git push is disabled on this relay" >&2
        echo "fatal: unable to access 'https://relay.example.com/...': The requested URL returned error: 403" >&2
        exit 1
        ;;
      auth_fail)
        echo "fatal: could not read Username for 'https://relay.example.com': terminal prompts disabled" >&2
        exit 1
        ;;
      succeed)
        exit 0
        ;;
      *)
        exit 1
        ;;
    esac
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "${stubs}/git"

  cat > "${stubs}/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

method="GET"
out_file=""
dump_hdr=""
write_fmt=""
url=""
has_range=false

while (( $# > 0 )); do
  case "$1" in
    -I|--head)
      method="HEAD"
      shift
      ;;
    -X)
      method="$2"
      shift 2
      ;;
    -o)
      out_file="$2"
      shift 2
      ;;
    -D)
      dump_hdr="$2"
      shift 2
      ;;
    -w)
      write_fmt="$2"
      shift 2
      ;;
    -H)
      if [[ "${2,,}" == range:* ]]; then
        has_range=true
      fi
      shift 2
      ;;
    --max-time|--data)
      shift 2
      ;;
    -*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done

if [[ -n "${STUB_CURL_LOG:-}" ]]; then
  printf '%s %s\n' "$method" "$url" >> "$STUB_CURL_LOG"
fi

emit_code() {
  local code="$1"
  if [[ "$write_fmt" == '%{http_code}' ]]; then
    printf '%s' "$code"
  fi
}

case "$url" in
  */healthz)
    emit_code "404"
    exit 0
    ;;
  */metrics)
    emit_code "404"
    exit 0
    ;;
  */github.com:443)
    emit_code "405"
    exit 0
    ;;
  */archive/*)
    if [[ "$method" == "HEAD" ]]; then
      emit_code "${STUB_ARCHIVE_HEAD_CODE:-405}"
      exit 0
    fi
    emit_code "${STUB_ARCHIVE_GET_CODE:-403}"
    exit 0
    ;;
  */api.github.com/repos/*/issues)
    emit_code "400"
    exit 0
    ;;
  */api.github.com/repos/*/releases/latest\?*)
    emit_code "400"
    exit 0
    ;;
  */api.github.com/repos/*/releases/latest)
    if [[ "$method" == "HEAD" ]]; then
      emit_code "${STUB_RMETA_HEAD_CODE:-405}"
      exit 0
    fi
    code="${STUB_RMETA_GET_CODE:-403}"
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '{"tag_name":"v1.0.0"}' > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  */api.github.com/repos/*/tags*)
    code="${STUB_RMETA_TAGS_CODE:-200}"
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '[{"name":"v1.0.0"}]' > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  */releases/*\?*)
    emit_code "400"
    exit 0
    ;;
  */releases/*)
    if [[ "$method" == "HEAD" ]]; then
      code="${STUB_RELEASE_HEAD_CODE:-405}"
      if [[ "$code" == "200" && -n "$dump_hdr" ]]; then
        printf 'HTTP/1.1 200 OK\r\nContent-Length: 128\r\n\r\n' > "$dump_hdr"
      fi
      emit_code "$code"
      exit 0
    fi
    if [[ "$has_range" == "true" && "${STUB_RELEASE_RANGE_CODE:-206}" == "206" ]]; then
      if [[ -n "$dump_hdr" ]]; then
        printf 'HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-63/128\r\n\r\n' > "$dump_hdr"
      fi
      if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
        printf '0123456789abcdef' > "$out_file"
      fi
      emit_code "206"
      exit 0
    fi
    emit_code "${STUB_RELEASE_GET_CODE:-403}"
    exit 0
    ;;
  */info/lfs/objects/batch)
    emit_code "${STUB_LFS_BATCH_CODE:-403}"
    exit 0
    ;;
  */info/refs\?service=git-upload-pack)
    if [[ -n "$dump_hdr" ]]; then
      printf 'HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm="GitHub"\r\n\r\n' > "$dump_hdr"
    fi
    emit_code "401"
    exit 0
    ;;
  *)
    emit_code "404"
    exit 0
    ;;
esac
EOF
  chmod 0755 "${stubs}/curl"
}

run_verify() {
  local dir="$1"
  shift
  PATH="${dir}/stubs:${PATH}" "$VERIFY_SH" "$@"
}

test_help_documents_skip_disabled_checks() {
  local out
  out="$("$VERIFY_SH" --help 2>&1)"
  grep -q -- '--skip-disabled-checks' <<< "$out"
  grep -q -- '--skip-large' <<< "$out"
  grep -q -- '--public' <<< "$out"
  grep -q -- '--loopback' <<< "$out"
  grep -q 'E2E_RELEASE_METADATA_REPO' <<< "$out"
}

test_default_readonly_relay_head_405_then_get_403() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_ARCHIVE_HEAD_CODE=405 \
    STUB_ARCHIVE_GET_CODE=403 \
    STUB_RELEASE_HEAD_CODE=405 \
    STUB_RELEASE_GET_CODE=403 \
    STUB_LFS_BATCH_CODE=403 \
    STUB_GIT_PUSH_MODE=reject_403 \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] archive download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] git lfs disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release metadata download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] read-only boundary enforced (git push rejected)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed$' <<< "$out"

  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS$' "$curl_log"
}

test_direct_head_403_skips_extra_get() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_ARCHIVE_HEAD_CODE=403 \
    STUB_RELEASE_HEAD_CODE=403 \
    STUB_RMETA_HEAD_CODE=403 \
    STUB_LFS_BATCH_CODE=403 \
    STUB_GIT_PUSH_MODE=reject_403 \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] archive download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed$' <<< "$out"

  grep -q '^HEAD .*/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^HEAD .*/releases/latest/download/SHA256SUMS$' "$curl_log"
  if grep -q '^GET .*/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/releases/' "$curl_log"; then
    return 1
  fi
}

test_multi_feature_hints_and_no_archive_get_download() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out=""
  if out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_ARCHIVE_HEAD_CODE=200 \
    STUB_RELEASE_HEAD_CODE=200 \
    STUB_RMETA_HEAD_CODE=200 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_GIT_PUSH_MODE=auth_fail \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"; then
    return 1
  fi

  grep -q 'expected HTTP 403 for archive path when E2E_ARCHIVE_URL is unset, got HEAD 200 .*E2E_ARCHIVE_URL.*--skip-disabled-checks' <<< "$out"
  grep -q 'expected HTTP 403 for release path when E2E_RELEASE_URL is unset, got HEAD 200 .*E2E_RELEASE_URL.*--skip-disabled-checks' <<< "$out"
  grep -q 'expected HTTP 403 for lfs batch path when E2E_LFS_REPO is unset, got 200 .*E2E_LFS_REPO.*--skip-disabled-checks' <<< "$out"
  grep -q 'git push failed with unexpected reason: .*E2E_PUSH_REPO.*--skip-disabled-checks' <<< "$out"

  if grep -q '^GET .*/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/releases/' "$curl_log"; then
    return 1
  fi
}

test_skip_disabled_checks_single_feature_release_run() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"
  local git_log="${dir}/git.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_GIT_LOG="$git_log" \
    STUB_ARCHIVE_HEAD_CODE=200 \
    STUB_RELEASE_HEAD_CODE=200 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_GIT_PUSH_MODE=auth_fail \
    E2E_RELEASE_URL="https://github.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] release HEAD (server-side redirect): HTTP 200, Content-Length=128 ' <<< "$out"
  grep -q '^\[PASS\] release Range GET: HTTP 206, 16 bytes ' <<< "$out"
  grep -q '^\[PASS\] release query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 7/7 passed, 0 failed$' <<< "$out"

  if grep -q '/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '/info/lfs/objects/batch' "$curl_log"; then
    return 1
  fi
  if grep -q 'push' "$git_log"; then
    return 1
  fi
}

test_skip_disabled_checks_skips_private_repo_push_rejection() {
  local dir="$1"
  make_stubs "$dir"
  local git_log="${dir}/git.log"

  local out
  out="$(
    STUB_GIT_LOG="$git_log" \
    STUB_GIT_PUSH_MODE=auth_fail \
    E2E_PRIVATE_REPO="acme/private-demo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] private repo unauthenticated probe (acme/private-demo): HTTP 401 with WWW-Authenticate$' <<< "$out"
  grep -q '^\[PASS\] private repo clone (--depth=1) + fetch --prune (acme/private-demo): ' <<< "$out"
  grep -q '^Summary: 6/6 passed, 0 failed$' <<< "$out"

  if grep -q 'push' "$git_log"; then
    return 1
  fi
}

test_release_metadata_enabled_checks() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] release metadata HEAD (staryxchen/gitrelay): HTTP 200 ' <<< "$out"
  grep -q '^\[PASS\] release metadata GET latest (staryxchen/gitrelay): HTTP 200, ' <<< "$out"
  grep -q '^\[PASS\] release metadata GET tags (staryxchen/gitrelay): HTTP 200, ' <<< "$out"
  grep -q '^\[PASS\] release metadata disallowed API path rejected (HTTP 400)$' <<< "$out"
  grep -q '^\[PASS\] release metadata disallowed query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed$' <<< "$out"

  grep -q '^HEAD https://relay\.example\.com/https://api\.github\.com/repos/staryxchen/gitrelay/releases/latest$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://api\.github\.com/repos/staryxchen/gitrelay/tags?per_page=1&page=1$' "$curl_log"
}

run_test "runner enforces errexit in test subshells" test_runner_enforces_errexit_in_subshell
run_test "help documents --skip-disabled-checks and existing flags" test_help_documents_skip_disabled_checks
run_test "default read-only relay checks HEAD 405 then GET 403 and passes" test_default_readonly_relay_head_405_then_get_403
run_test "direct HEAD 403 passes without issuing an extra GET" test_direct_head_403_skips_extra_get
run_test "multi-feature failures emit actionable hints without archive or release GET downloads" test_multi_feature_hints_and_no_archive_get_download
run_test "--skip-disabled-checks runs targeted release check without default-disabled failures" test_skip_disabled_checks_single_feature_release_run
run_test "--skip-disabled-checks skips private-repo push rejection check when E2E_PUSH_REPO is unset" test_skip_disabled_checks_skips_private_repo_push_rejection
run_test "--skip-disabled-checks runs targeted release metadata checks via E2E_RELEASE_METADATA_REPO" test_release_metadata_enabled_checks

printf '\nResults: %d run, %d failed\n' "$TESTS_RUN" "$TESTS_FAILED"
if (( TESTS_FAILED > 0 )); then
  exit 1
fi
