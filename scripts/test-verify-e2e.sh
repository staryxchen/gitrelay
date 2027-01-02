#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
VERIFY_SH="${repo_root}/scripts/verify-e2e.sh"

# shellcheck source=scripts/test-lib.sh
source "${repo_root}/scripts/test-lib.sh"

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
    clone_url=""
    for arg in "$@"; do
      if [[ "$arg" == http://* || "$arg" == https://* ]]; then
        clone_url="$arg"
      fi
    done
    case "${STUB_GIT_CLONE_MODE:-ok}" in
      fail_403)
        echo "remote: repository not allowed" >&2
        echo "fatal: unable to access '${clone_url}': The requested URL returned error: 403" >&2
        exit 1
        ;;
      fail_large_403)
        if [[ "$clone_url" == *"/${STUB_GIT_CLONE_FAIL_REPO:-golang/example}"* ]]; then
          echo "remote: repository not allowed" >&2
          echo "fatal: unable to access '${clone_url}': The requested URL returned error: 403" >&2
          exit 1
        fi
        ;;
      fail_502)
        echo "fatal: unable to access '${clone_url}': The requested URL returned error: 502" >&2
        exit 1
        ;;
    esac
    target="${*: -1}"
    mkdir -p "${target}/.git"
    if [[ "${STUB_GIT_LFS_POINTER:-0}" == "1" ]]; then
      cat > "${target}/sample.bin" <<'LFS_EOF'
version https://git-lfs.github.com/spec/v1
oid sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
size 128
LFS_EOF
    fi
    exit 0
    ;;
  ls-files)
    if [[ "${STUB_GIT_LFS_POINTER:-0}" == "1" ]]; then
      printf 'sample.bin\0'
    fi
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
if_none_match=""
req_data=""
noproxy_val=""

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
      elif [[ "${2,,}" == if-none-match:* ]]; then
        if_none_match="${2#*:}"
        if_none_match="${if_none_match#"${if_none_match%%[![:space:]]*}"}"
      fi
      shift 2
      ;;
    --noproxy)
      noproxy_val="$2"
      shift 2
      ;;
    --data)
      req_data="$2"
      shift 2
      ;;
    --max-time)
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
if [[ -n "${STUB_CURL_NOPROXY_LOG:-}" ]]; then
  printf '%s %s %s\n' "${noproxy_val:-<none>}" "$method" "$url" >> "$STUB_CURL_NOPROXY_LOG"
fi

emit_code() {
  local code="$1"
  if [[ "$write_fmt" == '%{http_code}' ]]; then
    printf '%s' "$code"
  fi
}

if [[ "${STUB_FAIL_ON_PROXY:-0}" == "1" && -n "${HTTP_PROXY:-}${http_proxy:-}${ALL_PROXY:-}" && "$noproxy_val" != "*" ]]; then
  emit_code "000"
  echo "curl: (7) Failed to connect to proxy" >&2
  exit 7
fi

if [[ "$method" == "PUT" ]]; then
  code="${STUB_PUT_CODE:-405}"
  rc="${STUB_PUT_RC:-0}"
  allow="${STUB_PUT_ALLOW-GET, POST}"
  if [[ -n "${STUB_PUT_ERR:-}" ]]; then
    printf '%s\n' "$STUB_PUT_ERR" >&2
  fi
  if [[ -n "$dump_hdr" ]]; then
    if [[ -n "$allow" ]]; then
      printf 'HTTP/1.1 %s Method Not Allowed\r\nAllow: %s\r\n\r\n' "$code" "$allow" > "$dump_hdr"
    else
      printf 'HTTP/1.1 %s Method Not Allowed\r\n\r\n' "$code" > "$dump_hdr"
    fi
  fi
  emit_code "$code"
  exit "$rc"
fi

case "$url" in
  https://relay.example.com/|http://127.0.0.1/|http://127.0.0.1:*/|http://\[::1\]/|http://\[::1\]:*/|http://localhost/|http://localhost:*/)
    code="${STUB_LANDING_CODE:-200}"
    ct="${STUB_LANDING_CT:-text/plain; charset=utf-8}"
    if [[ -n "$dump_hdr" ]]; then
      printf 'HTTP/1.1 %s OK\r\nContent-Type: %s\r\n\r\n' "$code" "$ct" > "$dump_hdr"
    fi
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '%b' "${STUB_LANDING_BODY:-service: gitrelay\ncapabilities:\n  clone_fetch: enabled\n}" > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  http://127.0.0.1/healthz|http://127.0.0.1:*/healthz|http://\[::1\]/healthz|http://\[::1\]:*/healthz|http://localhost/healthz|http://localhost:*/healthz)
    code="${STUB_HEALTHZ_CODE:-200}"
    rc="${STUB_HEALTHZ_RC:-0}"
    if [[ -n "${STUB_HEALTHZ_ERR:-}" ]]; then
      printf '%s\n' "$STUB_HEALTHZ_ERR" >&2
    fi
    if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '%s\n' "${STUB_HEALTHZ_BODY-ok}" > "$out_file"
    fi
    emit_code "$code"
    exit "$rc"
    ;;
  http://127.0.0.1/metrics|http://127.0.0.1:*/metrics|http://\[::1\]/metrics|http://\[::1\]:*/metrics|http://localhost/metrics|http://localhost:*/metrics)
    code="${STUB_METRICS_CODE:-200}"
    rc="${STUB_METRICS_RC:-0}"
    if [[ -n "${STUB_METRICS_ERR:-}" ]]; then
      printf '%s\n' "$STUB_METRICS_ERR" >&2
    fi
    if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '%s\n' "${STUB_METRICS_BODY-gitrelay_requests_total 1}" > "$out_file"
    fi
    emit_code "$code"
    exit "$rc"
    ;;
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
  */raw.githubusercontent.com/*\?*|*/github.com/*/*/raw/*\?*|*/github.com/*/*/blob/*\?*)
    emit_code "400"
    exit 0
    ;;
  */raw.githubusercontent.com/*|*/github.com/*/*/raw/*|*/github.com/*/*/blob/*)
    if [[ "$method" == "HEAD" ]]; then
      emit_code "${STUB_RAW_HEAD_CODE:-405}"
      exit 0
    fi
    if [[ "$has_range" == "true" && "${STUB_RAW_RANGE_CODE:-}" == "206" ]]; then
      if [[ -n "$dump_hdr" ]]; then
        printf 'HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-15/128\r\n\r\n' > "$dump_hdr"
      fi
      if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
        printf '0123456789abcdef' > "$out_file"
      fi
      emit_code "206"
      exit 0
    fi
    code="${STUB_RAW_GET_CODE:-403}"
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf 'raw file body\n' > "$out_file"
    fi
    emit_code "$code"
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
    if [[ -n "$if_none_match" ]]; then
      code="${STUB_RMETA_304_CODE:-304}"
      if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
        printf '%s' "${STUB_RMETA_304_BODY-}" > "$out_file"
      fi
      emit_code "$code"
      exit 0
    fi
    code="${STUB_RMETA_GET_CODE:-403}"
    etag="${STUB_RMETA_ETAG-W/\"abc123\"}"
    if [[ "$code" == "200" && -n "$dump_hdr" ]]; then
      if [[ -n "$etag" ]]; then
        printf 'HTTP/1.1 200 OK\r\nETag: %s\r\n\r\n' "$etag" > "$dump_hdr"
      else
        printf 'HTTP/1.1 200 OK\r\n\r\n' > "$dump_hdr"
      fi
    fi
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '{"tag_name":"v1.0.0"}' > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  */api.github.com/repos/*/releases/tags/*..*|*/api.github.com/repos/*/releases/tags/*%2[Ee]%2[Ee]*)
    emit_code "${STUB_RMETA_BAD_TAG_CODE:-400}"
    exit 0
    ;;
  */api.github.com/repos/*/releases/tags/*)
    code="${STUB_RMETA_TAG_CODE:-200}"
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      default_tag_body='{"tag_name":"v1/sub/v1.0.0"}'
      printf '%s' "${STUB_RMETA_TAG_BODY-$default_tag_body}" > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  */api.github.com/repos/*/tags*)
    code="${STUB_RMETA_TAGS_CODE:-200}"
    link="${STUB_RMETA_TAGS_LINK-<https://api.github.com/repositories/1/tags?per_page=1&page=2>; rel=\"next\"}"
    if [[ "$code" == "200" && -n "$dump_hdr" ]]; then
      if [[ -n "$link" ]]; then
        printf 'HTTP/1.1 200 OK\r\nLink: %s\r\n\r\n' "$link" > "$dump_hdr"
      else
        printf 'HTTP/1.1 200 OK\r\n\r\n' > "$dump_hdr"
      fi
    fi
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
  */info/lfs/objects/batch\?*)
    emit_code "400"
    exit 0
    ;;
  */info/lfs/objects/batch)
    if [[ "$req_data" == *'"operation":"upload"'* ]]; then
      emit_code "${STUB_LFS_UPLOAD_CODE:-403}"
      exit 0
    fi
    code="${STUB_LFS_BATCH_CODE:-403}"
    if [[ "$code" == "200" && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '{"transfer":"basic","objects":[{"oid":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","size":128,"actions":{"download":{"href":"https://relay.example.com/https://objects.githubusercontent.com/lfs/obj1"}}}]}' > "$out_file"
    fi
    emit_code "$code"
    exit 0
    ;;
  */objects.githubusercontent.com/*)
    code="${STUB_LFS_OBJ_CODE:-206}"
    rc="${STUB_LFS_OBJ_RC:-0}"
    if [[ -n "${STUB_LFS_OBJ_ERR:-}" ]]; then
      printf '%s\n' "$STUB_LFS_OBJ_ERR" >&2
    fi
    if [[ ( "$code" == "206" || "$code" == "200" ) && -n "$out_file" && "$out_file" != "/dev/null" ]]; then
      printf '0123456789abcdef' > "$out_file"
    fi
    emit_code "$code"
    exit "$rc"
    ;;
  */info/refs\?service=git-upload-pack)
    if [[ -n "${STUB_BLOCKED_REPO:-}" && "$url" == *"/${STUB_BLOCKED_REPO}.git/info/refs?service=git-upload-pack" ]]; then
      code="${STUB_BLOCKED_CODE:-403}"
      if [[ -n "$out_file" && "$out_file" != "/dev/null" ]]; then
        printf '%s\n' "${STUB_BLOCKED_BODY-repository not allowed}" > "$out_file"
      fi
      emit_code "$code"
      exit 0
    fi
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
  grep -q -- '--landing-page-disabled' <<< "$out"
  grep -q 'E2E_RAW_URL' <<< "$out"
  grep -q 'E2E_LANDING_PAGE' <<< "$out"
  grep -q 'E2E_BLOCKED_REPO' <<< "$out"
  grep -q 'E2E_RELEASE_METADATA_REPO' <<< "$out"
  grep -q 'E2E_RELEASE_METADATA_TAG' <<< "$out"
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
    STUB_RAW_HEAD_CODE=405 \
    STUB_RAW_GET_CODE=403 \
    STUB_LFS_BATCH_CODE=403 \
    STUB_GIT_PUSH_MODE=reject_403 \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] HTTP PUT rejected (HTTP 405, Allow: GET, POST)$' <<< "$out"
  grep -q '^\[PASS\] landing page (GET /): HTTP 200, text/plain capability summary$' <<< "$out"
  grep -q '^\[PASS\] archive download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] raw download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] git lfs disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release metadata download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] read-only boundary enforced (git push rejected)$' <<< "$out"
  grep -q '^Summary: 12/12 passed, 0 failed, 9 skipped$' <<< "$out"

  grep -q '^PUT https://relay\.example\.com/$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/$' "$curl_log"
  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS$' "$curl_log"
  grep -q '^HEAD https://relay\.example\.com/https://raw\.githubusercontent\.com/staryxchen/gitrelay/main/README\.md$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://raw\.githubusercontent\.com/staryxchen/gitrelay/main/README\.md$' "$curl_log"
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
    STUB_RAW_HEAD_CODE=403 \
    STUB_RMETA_HEAD_CODE=403 \
    STUB_LFS_BATCH_CODE=403 \
    STUB_GIT_PUSH_MODE=reject_403 \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] archive download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] release download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^\[PASS\] raw download disabled by default (HTTP 403)$' <<< "$out"
  grep -q '^Summary: 12/12 passed, 0 failed, 9 skipped$' <<< "$out"

  grep -q '^HEAD .*/archive/refs/heads/main\.tar\.gz$' "$curl_log"
  grep -q '^HEAD .*/releases/latest/download/SHA256SUMS$' "$curl_log"
  grep -q '^HEAD .*/raw\.githubusercontent\.com/staryxchen/gitrelay/main/README\.md$' "$curl_log"
  if grep -q '^GET .*/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/releases/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/raw\.githubusercontent\.com/' "$curl_log"; then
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
    STUB_RAW_HEAD_CODE=200 \
    STUB_RMETA_HEAD_CODE=200 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_GIT_PUSH_MODE=auth_fail \
    run_verify "$dir" --skip-large https://relay.example.com 2>&1
  )"; then
    return 1
  fi

  grep -q 'expected HTTP 403 for archive path when E2E_ARCHIVE_URL is unset, got HEAD 200 .*E2E_ARCHIVE_URL.*--skip-disabled-checks' <<< "$out"
  grep -q 'expected HTTP 403 for release path when E2E_RELEASE_URL is unset, got HEAD 200 .*E2E_RELEASE_URL.*--skip-disabled-checks' <<< "$out"
  grep -q 'expected HTTP 403 for raw path when E2E_RAW_URL is unset, got HEAD 200 .*E2E_RAW_URL.*--skip-disabled-checks' <<< "$out"
  grep -q 'expected HTTP 403 for lfs batch path when E2E_LFS_REPO is unset, got 200 .*E2E_LFS_REPO.*--skip-disabled-checks' <<< "$out"
  grep -q 'git push failed with unexpected reason: .*E2E_PUSH_REPO.*--skip-disabled-checks' <<< "$out"

  if grep -q '^GET .*/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/releases/' "$curl_log"; then
    return 1
  fi
  if grep -q '^GET .*/raw\.githubusercontent\.com/' "$curl_log"; then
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
    STUB_RAW_HEAD_CODE=200 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_GIT_PUSH_MODE=auth_fail \
    E2E_RELEASE_URL="https://github.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"

  grep -q '^\[PASS\] release HEAD (server-side redirect): HTTP 200, Content-Length=128 ' <<< "$out"
  grep -q '^\[PASS\] release Range GET: HTTP 206, 16 bytes ' <<< "$out"
  grep -q '^\[PASS\] release query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"

  if grep -q '/archive/' "$curl_log"; then
    return 1
  fi
  if grep -q '/raw\.githubusercontent\.com/' "$curl_log"; then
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
  grep -q '^Summary: 8/8 passed, 0 failed, 11 skipped$' <<< "$out"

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
  grep -q '^\[PASS\] release metadata conditional GET (staryxchen/gitrelay): HTTP 304 Not Modified ' <<< "$out"
  grep -q '^\[PASS\] release metadata GET tags (staryxchen/gitrelay): HTTP 200, ' <<< "$out"
  grep -q '^\[PASS\] release metadata tags pagination (staryxchen/gitrelay): Link header present$' <<< "$out"
  grep -q '^\[PASS\] release metadata traversal tag rejected (HTTP 400)$' <<< "$out"
  grep -q '^\[PASS\] release metadata disallowed API path rejected (HTTP 400)$' <<< "$out"
  grep -q '^\[PASS\] release metadata disallowed query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 14/14 passed, 0 failed, 11 skipped$' <<< "$out"

  grep -q '^HEAD https://relay\.example\.com/https://api\.github\.com/repos/staryxchen/gitrelay/releases/latest$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://api\.github\.com/repos/staryxchen/gitrelay/tags?per_page=1&page=1$' "$curl_log"
  grep -q '^GET https://relay\.example\.com/https://api\.github\.com/repos/staryxchen/gitrelay/releases/tags/v1%2F\.\.%2Fv2$' "$curl_log"
}

test_raw_download_enabled_both_hosts() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_RAW_HEAD_CODE=200 \
    STUB_RAW_RANGE_CODE=206 \
    E2E_RAW_URL="https://raw.githubusercontent.com/staryxchen/gitrelay/main/README.md" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] raw HEAD: HTTP 200 ' <<< "$out"
  grep -q '^\[PASS\] raw GET: HTTP 206, 16 bytes ' <<< "$out"
  grep -q '^\[PASS\] raw query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"
  grep -q '^HEAD https://relay\.example\.com/https://raw\.githubusercontent\.com/staryxchen/gitrelay/main/README\.md$' "$curl_log"

  : > "$curl_log"
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_RAW_HEAD_CODE=200 \
    STUB_RAW_GET_CODE=200 \
    E2E_RAW_URL="https://github.com/staryxchen/gitrelay/raw/main/scripts/verify-e2e.sh" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] raw HEAD: HTTP 200 ' <<< "$out"
  grep -q '^\[PASS\] raw GET: HTTP 200, 14 bytes ' <<< "$out"
  grep -q '^\[PASS\] raw query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"
  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/raw/main/scripts/verify-e2e\.sh$' "$curl_log"

  : > "$curl_log"
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_RAW_HEAD_CODE=200 \
    STUB_RAW_GET_CODE=200 \
    E2E_RAW_URL="https://github.com/staryxchen/gitrelay/blob/main/scripts/verify-e2e.sh" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] raw HEAD: HTTP 200 ' <<< "$out"
  grep -q '^\[PASS\] raw GET: HTTP 200, 14 bytes ' <<< "$out"
  grep -q '^\[PASS\] raw query parameter rejected (HTTP 400)$' <<< "$out"
  grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"
  grep -q '^HEAD https://relay\.example\.com/https://github\.com/staryxchen/gitrelay/blob/main/scripts/verify-e2e\.sh$' "$curl_log"

  local segs_29="a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/r/s/t/u/v/w/x/y/z/1/2/3"
  local seg200 seg208
  seg200="$(printf 'a%.0s' {1..200})"
  seg208="$(printf 'b%.0s' {1..208})"
  local raw_repo_url
  for raw_repo_url in \
    "https://github.com/owner/raw/raw/main/a.txt" \
    "https://github.com/owner/raw/raw/${segs_29}" \
    "https://github.com/owner/blob/blob/main/a.txt" \
    "https://github.com/owner/blob/blob/${segs_29}" \
    "https://github.com/owner/blob/blob/${seg200}/${seg200}/${seg200}/${seg200}/${seg208}"; do
    out="$(
      STUB_RAW_HEAD_CODE=200 \
      STUB_RAW_GET_CODE=200 \
      E2E_RAW_URL="$raw_repo_url" \
      run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
    )"
    grep -q '^\[PASS\] raw HEAD: HTTP 200 ' <<< "$out"
    grep -q '^\[PASS\] raw GET: HTTP 200, 14 bytes ' <<< "$out"
    grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"
  done
}

test_raw_url_validation_rejections() {
  local dir="$1"
  make_stubs "$dir"

  local segs_31="a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/r/s/t/u/v/w/x/y/z/1/2/3/4/5"
  local segs_30="a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/r/s/t/u/v/w/x/y/z/1/2/3/4"
  local seg200 seg209
  seg200="$(printf 'a%.0s' {1..200})"
  seg209="$(printf 'c%.0s' {1..209})"
  local seg256
  seg256="$(printf 'b%.0s' {1..256})"

  local bad_url
  for bad_url in \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main" \
    "https://github.com/staryxchen/gitrelay/raw/main" \
    "https://github.com/staryxchen/gitrelay/blob/main" \
    "https://github.com/owner/blob" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay.git/main/README.md" \
    "https://github.com/staryxchen/gitrelay.git/raw/main/README.md" \
    "https://github.com/staryxchen/gitrelay.git/blob/main/README.md" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main/README.md?token=1" \
    "https://github.com/staryxchen/gitrelay/blob/main/README.md?token=1" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main/../README.md" \
    "https://github.com/staryxchen/gitrelay/raw/main/%2e%2e/README.md" \
    "https://github.com/staryxchen/gitrelay/blob/main/%2e%2e/README.md" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main/a%2Fb.txt" \
    "https://github.com/staryxchen/gitrelay/raw/main/a%2fb.txt" \
    "https://github.com/staryxchen/gitrelay/blob/main/a%2fb.txt" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/${segs_31}" \
    "https://github.com/staryxchen/gitrelay/raw/${segs_30}" \
    "https://github.com/owner/raw/raw/${segs_30}" \
    "https://github.com/staryxchen/gitrelay/blob/${segs_30}" \
    "https://github.com/owner/blob/blob/${segs_30}" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main/${seg256}" \
    "https://github.com/owner/blob/blob/${seg200}/${seg200}/${seg200}/${seg200}/${seg209}" \
    "https://raw.githubusercontent.com/staryxchen/gitrelay/main/${seg200}/${seg200}/${seg200}/${seg200}/${seg200}/${seg200}"; do
    if E2E_RAW_URL="$bad_url" run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
      echo "expected validation failure for E2E_RAW_URL=${bad_url}" >&2
      return 1
    fi
  done
}

test_landing_page_enabled_and_disabled() {
  local dir="$1"
  make_stubs "$dir"

  local out
  out="$(
    STUB_LANDING_CODE=400 \
    E2E_LANDING_PAGE=false \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] landing page disabled (GET /): HTTP 400$' <<< "$out"
  grep -q '^Summary: 6/6 passed, 0 failed, 11 skipped$' <<< "$out"

  out="$(
    STUB_LANDING_CODE=400 \
    run_verify "$dir" --skip-large --skip-disabled-checks --landing-page-disabled https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] landing page disabled (GET /): HTTP 400$' <<< "$out"
  grep -q '^Summary: 6/6 passed, 0 failed, 11 skipped$' <<< "$out"

  if out="$(
    STUB_LANDING_CODE=400 \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q 'landing page (GET /) failed: .*E2E_LANDING_PAGE=false.*--landing-page-disabled' <<< "$out"

  if STUB_LANDING_CT="text/html; charset=utf-8" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    return 1
  fi

  if STUB_LANDING_BODY="service: gitrelay\n" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    return 1
  fi

  if E2E_LANDING_PAGE=maybe \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    return 1
  fi

  if E2E_LANDING_PAGE="" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    return 1
  fi
}

test_slashed_and_encoded_release_tag_validation() {
  local dir="$1"
  make_stubs "$dir"

  local out
  local valid_url
  for valid_url in \
    "https://github.com/staryxchen/gitrelay/releases/download/v1/sub/v1.0.0/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/v1%2Fsub%2fv1.0.0/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/t1/t2/t3/t4/t5/t6/t7/t8/t9/t10/t11/SHA256SUMS" \
    "https://github.com/owner/releases/releases/download/v1/a.bin" \
    "https://github.com/owner/releases/releases/latest/download/a.bin" \
    "https://github.com/owner/releases/releases/download/t1/t2/t3/t4/t5/t6/t7/t8/t9/t10/t11/a.bin"; do
    out="$(
      STUB_RELEASE_HEAD_CODE=200 \
      E2E_RELEASE_URL="$valid_url" \
      run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
    )"
    grep -q '^\[PASS\] release HEAD (server-side redirect): HTTP 200, Content-Length=128 ' <<< "$out"
    grep -q '^Summary: 9/9 passed, 0 failed, 10 skipped$' <<< "$out"
  done

  local seg200
  seg200="$(printf 'a%.0s' {1..200})"
  local seg256
  seg256="$(printf 'b%.0s' {1..256})"

  local bad_url
  for bad_url in \
    "https://github.com/staryxchen/gitrelay/releases/download/t1/t2/t3/t4/t5/t6/t7/t8/t9/t10/t11/t12/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/t1%2Ft2%2Ft3%2Ft4%2Ft5%2Ft6%2Ft7%2Ft8%2Ft9%2Ft10%2Ft11%2Ft12/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/${seg200}/${seg200}/${seg200}/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/${seg256}/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/v1%2F..%2Fv2/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/v1%2F%2e%2e%2Fv2/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/%2Fv1/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/v1%2F%2Fv2/SHA256SUMS" \
    "https://github.com/staryxchen/gitrelay/releases/download/v1/bad%2Fasset.tar.gz" \
    "https://github.com/staryxchen/gitrelay/releases/latest/download/bad%2Fasset.tar.gz"; do
    if E2E_RELEASE_URL="$bad_url" run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
      echo "expected validation failure for E2E_RELEASE_URL=${bad_url}" >&2
      return 1
    fi
  done

  if E2E_ARCHIVE_URL="https://github.com/staryxchen/gitrelay/archive/refs/heads/a%2Fb.tar.gz" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    echo "expected validation failure for %2F in E2E_ARCHIVE_URL" >&2
    return 1
  fi
}

test_clone_403_recovery_hints() {
  local dir="$1"
  make_stubs "$dir"

  local out=""
  if out="$(
    STUB_GIT_CLONE_MODE=fail_403 \
    run_verify "$dir" --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] clone (no \.git) failed: .*E2E_REPO' <<< "$out"
  grep -q '^\[FAIL\] clone (\.git) failed: .*E2E_REPO' <<< "$out"
  grep -q '^\[FAIL\] shallow clone (golang/example) failed: .*E2E_LARGE_REPO.*--skip-large' <<< "$out"

  out=""
  if out="$(
    STUB_GIT_CLONE_MODE=fail_large_403 \
    E2E_REPO="my-org/allowed-repo" \
    run_verify "$dir" --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[PASS\] clone (no \.git) + fetch --prune: ' <<< "$out"
  grep -q '^\[PASS\] clone (\.git): ' <<< "$out"
  grep -q '^\[FAIL\] shallow clone (golang/example) failed: .*E2E_LARGE_REPO.*--skip-large' <<< "$out"

  out=""
  if out="$(
    STUB_GIT_CLONE_MODE=fail_502 \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  if grep -q 'ALLOWED_REPOS' <<< "$out"; then
    echo "unexpected ALLOWED_REPOS hint on non-403 clone failure" >&2
    return 1
  fi
}

test_blocked_repo_policy_checks() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out
  out="$(
    STUB_CURL_LOG="$curl_log" \
    STUB_BLOCKED_REPO="my-org/blocked-repo" \
    STUB_BLOCKED_CODE=403 \
    STUB_BLOCKED_BODY="repository not allowed" \
    E2E_REPO="my-org/allowed-repo" \
    E2E_BLOCKED_REPO="my-org/blocked-repo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] blocked repo rejected (my-org/blocked-repo): HTTP 403 repository not allowed$' <<< "$out"
  grep -q '^Summary: 7/7 passed, 0 failed, 10 skipped$' <<< "$out"
  grep -q '^GET https://relay\.example\.com/https://github\.com/my-org/blocked-repo\.git/info/refs?service=git-upload-pack$' "$curl_log"

  out="$(
    STUB_LANDING_CODE=400 \
    STUB_BLOCKED_REPO="my-org/blocked-repo" \
    STUB_BLOCKED_CODE=403 \
    STUB_BLOCKED_BODY="repository not allowed" \
    E2E_REPO="my-org/allowed-repo" \
    E2E_BLOCKED_REPO="my-org/blocked-repo" \
    run_verify "$dir" --skip-large --skip-disabled-checks --landing-page-disabled https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] landing page disabled (GET /): HTTP 400$' <<< "$out"
  grep -q '^\[PASS\] blocked repo rejected (my-org/blocked-repo): HTTP 403 repository not allowed$' <<< "$out"
  grep -q '^Summary: 7/7 passed, 0 failed, 10 skipped$' <<< "$out"

  if out="$(
    STUB_BLOCKED_REPO="my-org/blocked-repo" \
    STUB_BLOCKED_CODE=200 \
    STUB_BLOCKED_BODY="" \
    E2E_REPO="my-org/allowed-repo" \
    E2E_BLOCKED_REPO="my-org/blocked-repo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] blocked repo (my-org/blocked-repo): expected HTTP 403 with '\''repository not allowed'\'', got HTTP 200 ' <<< "$out"

  if out="$(
    STUB_BLOCKED_REPO="my-org/blocked-repo" \
    STUB_BLOCKED_CODE=403 \
    STUB_BLOCKED_BODY="authentication passthrough is disabled on this relay" \
    E2E_REPO="my-org/allowed-repo" \
    E2E_BLOCKED_REPO="my-org/blocked-repo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] blocked repo (my-org/blocked-repo): expected HTTP 403 with '\''repository not allowed'\'', got HTTP 403 with body: authentication passthrough is disabled on this relay[[:space:]]*$' <<< "$out"

  if E2E_REPO="my-org/demo" E2E_BLOCKED_REPO="MY-ORG/DEMO" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    echo "expected validation failure when E2E_BLOCKED_REPO matches E2E_REPO case-insensitively" >&2
    return 1
  fi

  if E2E_BLOCKED_REPO="my-org/blocked-repo.git" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    echo "expected validation failure for .git suffix in E2E_BLOCKED_REPO" >&2
    return 1
  fi
}

test_release_metadata_tag_checks_and_validation() {
  local dir="$1"
  make_stubs "$dir"
  local curl_log="${dir}/curl.log"

  local out valid_tag
  for valid_tag in \
    "v1.0.0" \
    "v1/sub/v1.0.0" \
    "v1%2Fsub%2fv1.0.0" \
    "t1/t2/t3/t4/t5/t6/t7/t8/t9/t10/t11"; do
    : > "$curl_log"
    out="$(
      STUB_CURL_LOG="$curl_log" \
      STUB_RMETA_HEAD_CODE=200 \
      STUB_RMETA_GET_CODE=200 \
      STUB_RMETA_TAGS_CODE=200 \
      STUB_RMETA_TAG_CODE=200 \
      E2E_RELEASE_METADATA_REPO="my-org/demo" \
      E2E_RELEASE_METADATA_TAG="$valid_tag" \
      run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
    )"
    grep -q "^\[PASS\] release metadata GET tag (my-org/demo ${valid_tag}): HTTP 200, " <<< "$out"
    grep -q '^\[PASS\] release metadata traversal tag rejected (HTTP 400)$' <<< "$out"
    grep -q '^Summary: 15/15 passed, 0 failed, 10 skipped$' <<< "$out"
    grep -Fq "GET https://relay.example.com/https://api.github.com/repos/my-org/demo/releases/tags/${valid_tag}" "$curl_log"
  done

  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_TAG_CODE=404 \
    E2E_RELEASE_METADATA_REPO="my-org/demo" \
    E2E_RELEASE_METADATA_TAG="v1/sub/v1.0.0" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata GET tag (my-org/demo v1/sub/v1\.0\.0) failed: expected HTTP 200 with non-empty body, got HTTP 404 ' <<< "$out"

  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_TAG_CODE=200 \
    STUB_RMETA_TAG_BODY="" \
    E2E_RELEASE_METADATA_REPO="my-org/demo" \
    E2E_RELEASE_METADATA_TAG="v1/sub/v1.0.0" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata GET tag (my-org/demo v1/sub/v1\.0\.0) failed: expected HTTP 200 with non-empty body, got HTTP 200 (rc=0, bytes=0)' <<< "$out"

  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_BAD_TAG_CODE=200 \
    E2E_RELEASE_METADATA_REPO="my-org/demo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] expected HTTP 400 for release metadata traversal tag, got 200$' <<< "$out"

  : > "$curl_log"
  if STUB_CURL_LOG="$curl_log" E2E_RELEASE_METADATA_TAG="v1.0.0" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
    echo "expected validation failure when E2E_RELEASE_METADATA_TAG is set without E2E_RELEASE_METADATA_REPO" >&2
    return 1
  fi
  if [[ -s "$curl_log" ]]; then
    echo "expected no network requests when E2E_RELEASE_METADATA_TAG fails validation" >&2
    return 1
  fi

  local seg200 seg256 bad_tag
  seg200="$(printf 'a%.0s' {1..200})"
  seg256="$(printf 'b%.0s' {1..256})"
  for bad_tag in \
    "t1/t2/t3/t4/t5/t6/t7/t8/t9/t10/t11/t12" \
    "t1%2Ft2%2Ft3%2Ft4%2Ft5%2Ft6%2Ft7%2Ft8%2Ft9%2Ft10%2Ft11%2Ft12" \
    "${seg200}/${seg200}/${seg200}" \
    "${seg256}" \
    "." \
    ".." \
    "v1/../v2" \
    "v1%2F..%2Fv2" \
    "v1%2F%2e%2e%2Fv2" \
    "/v1" \
    "v1/" \
    "v1//v2" \
    "%2Fv1" \
    "v1%2F" \
    "v1%2F%2Fv2" \
    "v1?extra=1" \
    "v1#frag" \
    "v1%252Fv2" \
    "v1%5Cv2" \
    "v1%00v2"; do
    : > "$curl_log"
    if STUB_CURL_LOG="$curl_log" E2E_RELEASE_METADATA_REPO="my-org/demo" E2E_RELEASE_METADATA_TAG="$bad_tag" \
      run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com >/dev/null 2>&1; then
      echo "expected validation failure for E2E_RELEASE_METADATA_TAG=${bad_tag}" >&2
      return 1
    fi
    if [[ -s "$curl_log" ]]; then
      echo "expected no network requests for invalid E2E_RELEASE_METADATA_TAG=${bad_tag}" >&2
      return 1
    fi
  done
}

test_loopback_bypasses_proxy_and_public_keeps_proxy() {
  local dir="$1"
  make_stubs "$dir"
  local noproxy_log="${dir}/noproxy.log"
  local target out

  for target in "http://127.0.0.1:8080" "http://[::1]:8080"; do
    : > "$noproxy_log"
    out="$(
      HTTP_PROXY="http://127.0.0.1:9" \
      http_proxy="http://127.0.0.1:9" \
      ALL_PROXY="http://127.0.0.1:9" \
      STUB_FAIL_ON_PROXY=1 \
      STUB_CURL_NOPROXY_LOG="$noproxy_log" \
      run_verify "$dir" --skip-large --skip-disabled-checks "$target" 2>&1
    )"
    grep -q '^\[PASS\] internal endpoints healthy on loopback (/healthz=ok, /metrics valid)$' <<< "$out"
    grep -q '^Summary: 6/6 passed, 0 failed, 11 skipped$' <<< "$out"
    grep -Fq "* GET ${target}/healthz" "$noproxy_log"
    grep -Fq "* GET ${target}/metrics" "$noproxy_log"
    grep -Fq "* GET ${target}/" "$noproxy_log"
    grep -Fq "* PUT ${target}/" "$noproxy_log"
    grep -Fq "* CONNECT ${target}/github.com:443" "$noproxy_log"
    if grep -q '^<none> ' "$noproxy_log"; then
      echo "expected all loopback curl probes to pass --noproxy '*' for ${target}" >&2
      cat "$noproxy_log" >&2
      return 1
    fi
  done

  : > "$noproxy_log"
  out="$(
    STUB_CURL_NOPROXY_LOG="$noproxy_log" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] internal endpoints hidden on public URL (/healthz=404, /metrics=404)$' <<< "$out"
  grep -q '^Summary: 6/6 passed, 0 failed, 11 skipped$' <<< "$out"
  grep -Fq "<none> GET https://relay.example.com/healthz" "$noproxy_log"
  grep -Fq "<none> GET https://relay.example.com/metrics" "$noproxy_log"
  grep -Fq "<none> GET https://relay.example.com/" "$noproxy_log"
  grep -Fq "<none> PUT https://relay.example.com/" "$noproxy_log"
  grep -Fq "<none> CONNECT https://relay.example.com/github.com:443" "$noproxy_log"
  if grep -q '^\* ' "$noproxy_log"; then
    echo "expected public mode curl probes to omit --noproxy" >&2
    cat "$noproxy_log" >&2
    return 1
  fi
}

test_put_method_rejection_and_allow_header() {
  local dir="$1"
  make_stubs "$dir"
  local out=""

  out="$(
    STUB_PUT_CODE=405 \
    STUB_PUT_ALLOW="GET, HEAD, POST" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] HTTP PUT rejected (HTTP 405, Allow: GET, HEAD, POST)$' <<< "$out"

  if out="$(
    STUB_PUT_CODE=405 \
    STUB_PUT_ALLOW="" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] HTTP PUT rejected with HTTP 405 but missing Allow header$' <<< "$out"

  if out="$(
    STUB_PUT_CODE=403 \
    STUB_PUT_ERR="curl: upstream proxy denied PUT" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] HTTP PUT unexpected result: expected HTTP 405 with Allow header, got HTTP 403 (rc=0) curl: upstream proxy denied PUT[[:space:]]*$' <<< "$out"
}

test_release_metadata_etag_304_and_link_edge_cases() {
  local dir="$1"
  make_stubs "$dir"
  local out=""

  # Missing ETag header (e.g. stripped by reverse proxy) must fail clearly
  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_ETAG="" \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata conditional GET (staryxchen/gitrelay) failed: missing ETag header in releases/latest response$' <<< "$out"

  # Non-304 response to If-None-Match must fail
  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_304_CODE=200 \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata conditional GET (staryxchen/gitrelay) failed: expected HTTP 304 with empty body, got HTTP 200 (rc=0, bytes=0)$' <<< "$out"

  # 304 response with non-empty body must fail
  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_304_CODE=304 \
    STUB_RMETA_304_BODY="unexpected" \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata conditional GET (staryxchen/gitrelay) failed: expected HTTP 304 with empty body, got HTTP 304 (rc=0, bytes=10)$' <<< "$out"

  # Missing Link header on tags (repo with <= 1 tag) records [SKIP] and still passes
  out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_TAGS_LINK="" \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[SKIP\] release metadata tags pagination (staryxchen/gitrelay): no Link header returned (repo may have <= 1 tag)$' <<< "$out"
  grep -q '^Summary: 13/13 passed, 0 failed, 12 skipped$' <<< "$out"

  # Link header present without rel= must fail
  if out="$(
    STUB_RMETA_HEAD_CODE=200 \
    STUB_RMETA_GET_CODE=200 \
    STUB_RMETA_TAGS_CODE=200 \
    STUB_RMETA_TAGS_LINK="<https://api.github.com/repositories/1/tags?page=2>" \
    E2E_RELEASE_METADATA_REPO="staryxchen/gitrelay" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] release metadata tags pagination (staryxchen/gitrelay) failed: Link header missing rel= ' <<< "$out"
}

test_loopback_health_and_metrics_failure_diagnostics() {
  local dir="$1"
  make_stubs "$dir"
  local out=""

  if out="$(
    STUB_HEALTHZ_CODE=503 \
    STUB_HEALTHZ_BODY="unhealthy" \
    STUB_METRICS_CODE=000 \
    STUB_METRICS_RC=7 \
    STUB_METRICS_ERR="curl: (7) Failed to connect to 127.0.0.1 port 8080" \
    run_verify "$dir" --skip-large --skip-disabled-checks http://127.0.0.1:8080 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] loopback /healthz or /metrics check failed: /healthz=HTTP 503 (rc=0) /metrics=HTTP 000 (rc=7, err=curl: (7) Failed to connect to 127\.0\.0\.1 port 8080[[:space:]]*)$' <<< "$out"
}

test_lfs_object_download_preserves_curl_stderr() {
  local dir="$1"
  make_stubs "$dir"
  local out=""

  out="$(
    STUB_GIT_LFS_POINTER=1 \
    STUB_LFS_UPLOAD_CODE=403 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_LFS_OBJ_CODE=206 \
    E2E_LFS_REPO="acme/lfs-demo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[PASS\] lfs object download (acme/lfs-demo): HTTP 206, 16 bytes ' <<< "$out"

  if out="$(
    STUB_GIT_LFS_POINTER=1 \
    STUB_LFS_UPLOAD_CODE=403 \
    STUB_LFS_BATCH_CODE=200 \
    STUB_LFS_OBJ_CODE=502 \
    STUB_LFS_OBJ_RC=22 \
    STUB_LFS_OBJ_ERR="curl: (22) upstream storage timeout Authorization: Bearer ghp_secret123456" \
    E2E_LFS_REPO="acme/lfs-demo" \
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] lfs object download (acme/lfs-demo) failed: expected HTTP 206 or 200, got HTTP 502 (rc=22, bytes=0) curl: (22) upstream storage timeout Authorization: Bearer \[REDACTED\][[:space:]]*$' <<< "$out"
  if grep -q 'ghp_secret123456' <<< "$out"; then
    echo "expected credentials to be redacted in LFS error output" >&2
    return 1
  fi
}

test_skip_reporting_lines_and_summary() {
  local dir="$1"
  make_stubs "$dir"
  local out=""

  out="$(
    run_verify "$dir" --skip-large --skip-disabled-checks https://relay.example.com 2>&1
  )"
  grep -q '^\[SKIP\] shallow clone (golang/example) (--skip-large)$' <<< "$out"
  grep -q '^\[SKIP\] default-disabled feature checks (--skip-disabled-checks)$' <<< "$out"
  grep -q '^\[SKIP\] read-only push rejection check (--skip-disabled-checks)$' <<< "$out"
  grep -q '^\[SKIP\] private repo checks (E2E_PRIVATE_REPO unset)$' <<< "$out"
  grep -q '^\[SKIP\] git push checks (E2E_PUSH_REPO unset)$' <<< "$out"
  grep -q '^\[SKIP\] release asset download checks (E2E_RELEASE_URL unset)$' <<< "$out"
  grep -q '^\[SKIP\] archive download checks (E2E_ARCHIVE_URL unset)$' <<< "$out"
  grep -q '^\[SKIP\] git lfs checks (E2E_LFS_REPO unset)$' <<< "$out"
  grep -q '^\[SKIP\] release metadata checks (E2E_RELEASE_METADATA_REPO unset)$' <<< "$out"
  grep -q '^\[SKIP\] raw file download checks (E2E_RAW_URL unset)$' <<< "$out"
  grep -q '^\[SKIP\] blocked repo policy check (E2E_BLOCKED_REPO unset)$' <<< "$out"
  grep -q '^Summary: 6/6 passed, 0 failed, 11 skipped$' <<< "$out"
}

run_test "runner enforces errexit in test subshells" test_runner_enforces_errexit_in_subshell
run_test "help documents --skip-disabled-checks, --landing-page-disabled, and overrides" test_help_documents_skip_disabled_checks
run_test "default read-only relay checks landing page and HEAD 405 then GET 403 and passes" test_default_readonly_relay_head_405_then_get_403
run_test "direct HEAD 403 passes without issuing an extra GET" test_direct_head_403_skips_extra_get
run_test "multi-feature failures emit actionable hints without archive, release, or raw GET downloads" test_multi_feature_hints_and_no_archive_get_download
run_test "--skip-disabled-checks runs targeted release check without default-disabled failures" test_skip_disabled_checks_single_feature_release_run
run_test "--skip-disabled-checks skips private-repo push rejection check when E2E_PUSH_REPO is unset" test_skip_disabled_checks_skips_private_repo_push_rejection
run_test "--skip-disabled-checks runs targeted release metadata checks via E2E_RELEASE_METADATA_REPO" test_release_metadata_enabled_checks
run_test "--skip-disabled-checks runs enabled raw checks for both raw.githubusercontent.com and github.com/raw" test_raw_download_enabled_both_hosts
run_test "E2E_RAW_URL validation rejects malformed, over-limit, dot-traversal, and %2F paths" test_raw_url_validation_rejections
run_test "landing page check validates GET / enabled and disabled modes" test_landing_page_enabled_and_disabled
run_test "E2E_RELEASE_URL accepts bounded slashed and %2F tags while rejecting over-limit and traversal paths" test_slashed_and_encoded_release_tag_validation
run_test "clone 403 failures emit E2E_REPO, E2E_LARGE_REPO, and --skip-large recovery hints" test_clone_403_recovery_hints
run_test "E2E_BLOCKED_REPO verifies HTTP 403 repository not allowed and rejects invalid or mismatched responses" test_blocked_repo_policy_checks
run_test "E2E_RELEASE_METADATA_TAG verifies slashed/%2F tags and rejects invalid or traversal inputs" test_release_metadata_tag_checks_and_validation
run_test "loopback mode passes --noproxy '*' on curl probes while public mode omits it" test_loopback_bypasses_proxy_and_public_keeps_proxy
run_test "HTTP PUT check enforces 405 with non-empty Allow header" test_put_method_rejection_and_allow_header
run_test "release metadata checks ETag/304 caching and Link pagination edge cases" test_release_metadata_etag_304_and_link_edge_cases
run_test "loopback /healthz and /metrics failures preserve HTTP status, exit code, and stderr" test_loopback_health_and_metrics_failure_diagnostics
run_test "LFS object download failures preserve redacted curl stderr" test_lfs_object_download_preserves_curl_stderr
run_test "skipped suites emit [SKIP] lines and are tallied in Summary" test_skip_reporting_lines_and_summary

finish_tests
