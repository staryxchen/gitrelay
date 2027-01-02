#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<EOF
usage: $0 [--public | --loopback] [--skip-large] [--skip-disabled-checks] [--landing-page-disabled] <RELAY_URL>

Run end-to-end checks against a live gitrelay endpoint.

Options:
  --public                 Check public endpoint behavior (/healthz and /metrics return 404)
  --loopback               Check loopback endpoint behavior (/healthz and /metrics healthy)
  --skip-large             Skip shallow streaming clone of E2E_LARGE_REPO
  --skip-disabled-checks   Skip default-disabled assertions for unset E2E_* overrides
  --landing-page-disabled  Expect GET / landing page to be disabled (HTTP 400 instead of HTTP 200)
  -h, --help               Show this help message

Examples:
  $0 https://relay.example.com
  $0 http://127.0.0.1:8080

Environment overrides:
  E2E_REPO                   Public GitHub OWNER/REPO for clone/fetch/push checks (default: staryxchen/gitrelay)
  E2E_LARGE_REPO             Public GitHub OWNER/REPO for shallow streaming check (default: golang/example)
  E2E_BLOCKED_REPO           Optional disallowed/blocked GitHub OWNER/REPO (must differ from E2E_REPO) for HTTP 403 policy rejection check
  E2E_PRIVATE_REPO           Optional private GitHub OWNER/REPO for 401 probe, clone, and fetch via existing credential.helper
  E2E_PUSH_REPO              Optional writable GitHub OWNER/REPO (must differ from E2E_REPO) for ephemeral branch push/fetch/delete
  E2E_RELEASE_URL            Optional public GitHub Release asset URL (https://github.com/OWNER/REPO/releases/...) for HEAD and Range checks
  E2E_ARCHIVE_URL            Optional public GitHub Archive URL (https://github.com/OWNER/REPO/archive/...[.tar.gz|.zip]) for HEAD and GET checks
  E2E_RAW_URL                Optional public GitHub Raw file URL (https://raw.githubusercontent.com/OWNER/REPO/REF/PATH or https://github.com/OWNER/REPO/raw/REF/PATH) for HEAD and GET checks
  E2E_LFS_REPO               Optional public GitHub OWNER/REPO with Git LFS objects for upload 403 rejection and read-only download checks
  E2E_RELEASE_METADATA_REPO  Optional public GitHub OWNER/REPO for read-only api.github.com release/tag metadata checks
  E2E_RELEASE_METADATA_TAG   Optional release tag (slashed or %2F-encoded) for /releases/tags/<tag> check (requires E2E_RELEASE_METADATA_REPO)
  E2E_LANDING_PAGE           Whether GET / landing page is expected to be enabled: true or false (default: true)
  E2E_TIMEOUT                Per-request curl timeout in seconds (default: 15)
EOF
}

validate_repo() {
  local var_name="$1"
  local value="$2"
  local LC_ALL=C

  if [[ ! "$value" =~ ^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$ ]] \
    || [[ "$value" == *.git ]] \
    || [[ "${value#*/}" == "." || "${value#*/}" == ".." ]]; then
    echo "error: ${var_name} must be OWNER/REPO without .git suffix" >&2
    exit 1
  fi
}

github_url_seg='([^[:space:]/?#\\%]|%[0-9A-Fa-f]{2})+'

decoded_segment_len() {
  local var_name="$1" part="$2"
  local LC_ALL=C
  local stripped esc_count dec_len
  stripped="${part//%/}"
  esc_count=$(( ${#part} - ${#stripped} ))
  dec_len=$(( ${#part} - 2 * esc_count ))
  if (( dec_len <= 0 || dec_len > 255 )); then
    echo "error: ${var_name} segment exceeds 255 bytes" >&2
    exit 1
  fi
  printf '%s' "$dec_len"
}

validate_github_download_url() {
  local var_name="$1" value="$2" kind="$3" tail_re="$4" expected="$5" allow_encoded_slash="${6:-false}"
  local LC_ALL=C
  local full_re="^https://github\\.com/[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}/${kind}/${tail_re}\$"
  local bad_pct_re='%([01][0-9A-Fa-f]|7[Ff]|2[Ff5]|5[Cc])'
  if [[ "$allow_encoded_slash" == "true" ]]; then
    bad_pct_re='%([01][0-9A-Fa-f]|7[Ff]|25|5[Cc])'
  fi

  if [[ ! "$value" =~ $full_re ]] \
    || [[ "$value" == *"/.git/"* ]] \
    || [[ "$value" == *".git/${kind}/"* ]] \
    || [[ "$value" == *"/./${kind}/"* ]] \
    || [[ "$value" == *"/../${kind}/"* ]] \
    || [[ "$value" =~ $bad_pct_re ]]; then
    echo "error: ${var_name} must be a public ${expected} URL without query" >&2
    exit 1
  fi
}

reject_dot_traversal() {
  local var_name="$1" tail="$2" part norm
  local -a parts=()
  IFS='/' read -r -a parts <<<"$tail"
  for part in "${parts[@]}"; do
    norm="${part//%2e/.}"
    norm="${norm//%2E/.}"
    if [[ "$norm" == "." || "$norm" == ".." ]]; then
      echo "error: ${var_name} must not contain dot traversal segments" >&2
      exit 1
    fi
  done
}

validate_release_url() {
  local var_name="$1" value="$2"
  local LC_ALL=C

  validate_github_download_url "$var_name" "$value" "releases" \
    "(download/(${github_url_seg}/)*${github_url_seg}|latest/download)/${github_url_seg}" \
    "https://github.com/OWNER/REPO/releases/(download/TAG|latest/download)/ASSET" \
    "true"

  local rest="${value#https://github.com/}"
  local owner="${rest%%/*}"
  rest="${rest#*/}"
  local rel_repo="${rest%%/*}"
  rest="${rest#*/}"
  local tail="${rest#*/}"
  local prefix="/${owner}/${rel_repo}/releases"
  local -a rel_parts=()
  IFS='/' read -r -a rel_parts <<<"$tail"

  if [[ "${rel_parts[0]}" == "latest" ]]; then
    local asset="${rel_parts[2]}"
    if [[ "$asset" =~ %2[Ff] ]]; then
      echo "error: ${var_name} asset must not contain encoded slash" >&2
      exit 1
    fi
    reject_dot_traversal "$var_name" "$asset"
    decoded_segment_len "$var_name" "$asset" >/dev/null
    return
  fi

  if (( 3 + ${#rel_parts[@]} > 16 )); then
    echo "error: ${var_name} has too many path segments" >&2
    exit 1
  fi

  local last_idx=$(( ${#rel_parts[@]} - 1 ))
  local asset="${rel_parts[$last_idx]}"
  if [[ "$asset" =~ %2[Ff] ]]; then
    echo "error: ${var_name} asset must not contain encoded slash" >&2
    exit 1
  fi
  reject_dot_traversal "$var_name" "$asset"
  local asset_len
  asset_len="$(decoded_segment_len "$var_name" "$asset")"

  local total_len=$(( ${#prefix} + 9 ))
  local tag_seg_count=0
  local i raw_tag norm_tag sub sub_len
  local -a sub_parts=()
  for (( i = 1; i < last_idx; i++ )); do
    raw_tag="${rel_parts[$i]}"
    norm_tag="${raw_tag//%2F/\/}"
    norm_tag="${norm_tag//%2f/\/}"
    if [[ "$norm_tag" == /* || "$norm_tag" == */ || "$norm_tag" == *//* ]]; then
      echo "error: ${var_name} must not contain empty tag segments" >&2
      exit 1
    fi
    IFS='/' read -r -a sub_parts <<<"$norm_tag"
    tag_seg_count=$(( tag_seg_count + ${#sub_parts[@]} ))
    if (( tag_seg_count > 11 )); then
      echo "error: ${var_name} has too many path segments" >&2
      exit 1
    fi
    for sub in "${sub_parts[@]}"; do
      reject_dot_traversal "$var_name" "$sub"
      sub_len="$(decoded_segment_len "$var_name" "$sub")"
      total_len=$(( total_len + 1 + sub_len ))
    done
  done

  total_len=$(( total_len + 1 + asset_len ))
  if (( total_len > 512 )); then
    echo "error: ${var_name} path exceeds 512 bytes" >&2
    exit 1
  fi
}

validate_archive_url() {
  local var_name="$1" value="$2"
  local LC_ALL=C

  validate_github_download_url "$var_name" "$value" "archive" \
    "(${github_url_seg}/)*${github_url_seg}\\.(tar\\.gz|zip)" \
    "https://github.com/OWNER/REPO/archive/...(.tar.gz|.zip)"
  local rest="${value#https://github.com/}"
  local owner="${rest%%/*}"
  rest="${rest#*/}"
  local arc_repo="${rest%%/*}"
  rest="${rest#*/}"
  local tail="${rest#*/}"
  local prefix="/${owner}/${arc_repo}/archive"
  local part dec_len
  local total_len=${#prefix}
  local -a arc_parts=()
  IFS='/' read -r -a arc_parts <<<"$tail"
  if (( ${#arc_parts[@]} > 13 )); then
    echo "error: ${var_name} has too many path segments" >&2
    exit 1
  fi
  reject_dot_traversal "$var_name" "$tail"
  for part in "${arc_parts[@]}"; do
    dec_len="$(decoded_segment_len "$var_name" "$part")"
    total_len=$(( total_len + 1 + dec_len ))
  done
  if (( total_len > 512 )); then
    echo "error: ${var_name} path exceeds 512 bytes" >&2
    exit 1
  fi
}

validate_raw_url() {
  local var_name="$1" value="$2"
  local LC_ALL=C
  local prefix="" tail="" base_segs=0

  if [[ "$value" == https://raw.githubusercontent.com/* ]]; then
    local raw_re="^https://raw\\.githubusercontent\\.com/[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}/${github_url_seg}(/${github_url_seg})+\$"
    local bad_pct_re='%([01][0-9A-Fa-f]|7[Ff]|2[Ff5]|5[Cc])'
    if [[ ! "$value" =~ $raw_re ]] || [[ "$value" =~ $bad_pct_re ]]; then
      echo "error: ${var_name} must be a public https://raw.githubusercontent.com/OWNER/REPO/REF/PATH or https://github.com/OWNER/REPO/raw/REF/PATH URL without query" >&2
      exit 1
    fi
    local rest="${value#https://raw.githubusercontent.com/}"
    local owner="${rest%%/*}"
    rest="${rest#*/}"
    local raw_repo="${rest%%/*}"
    tail="${rest#*/}"
    if [[ "$raw_repo" == *.git || "$raw_repo" == "." || "$raw_repo" == ".." ]]; then
      echo "error: ${var_name} must be a public https://raw.githubusercontent.com/OWNER/REPO/REF/PATH or https://github.com/OWNER/REPO/raw/REF/PATH URL without query" >&2
      exit 1
    fi
    prefix="/${owner}/${raw_repo}"
    base_segs=2
  elif [[ "$value" == https://github.com/* ]]; then
    validate_github_download_url "$var_name" "$value" "raw" \
      "${github_url_seg}(/${github_url_seg})+" \
      "https://raw.githubusercontent.com/OWNER/REPO/REF/PATH or https://github.com/OWNER/REPO/raw/REF/PATH"
    local rest="${value#https://github.com/}"
    local owner="${rest%%/*}"
    rest="${rest#*/}"
    local raw_repo="${rest%%/*}"
    rest="${rest#*/}"
    tail="${rest#*/}"
    prefix="/${owner}/${raw_repo}/raw"
    base_segs=3
  else
    echo "error: ${var_name} must be a public https://raw.githubusercontent.com/OWNER/REPO/REF/PATH or https://github.com/OWNER/REPO/raw/REF/PATH URL without query" >&2
    exit 1
  fi

  local -a raw_parts=()
  IFS='/' read -r -a raw_parts <<<"$tail"
  if (( base_segs + ${#raw_parts[@]} > 32 )); then
    echo "error: ${var_name} has too many path segments" >&2
    exit 1
  fi
  reject_dot_traversal "$var_name" "$tail"
  local part dec_len
  local total_len=${#prefix}
  for part in "${raw_parts[@]}"; do
    dec_len="$(decoded_segment_len "$var_name" "$part")"
    total_len=$(( total_len + 1 + dec_len ))
  done
  if (( total_len > 1024 )); then
    echo "error: ${var_name} path exceeds 1024 bytes" >&2
    exit 1
  fi
}

validate_release_metadata_tag() {
  local var_name="$1" rel_repo="$2" value="$3"
  local LC_ALL=C
  local tag_re="^${github_url_seg}(/${github_url_seg})*\$"
  local bad_pct_re='%([01][0-9A-Fa-f]|7[Ff]|25|5[Cc])'

  if [[ ! "$value" =~ $tag_re ]] || [[ "$value" =~ $bad_pct_re ]]; then
    echo "error: ${var_name} must be a valid release tag without query, fragment, empty segments, or disallowed escapes" >&2
    exit 1
  fi

  local -a raw_parts=()
  IFS='/' read -r -a raw_parts <<<"$value"
  if (( 5 + ${#raw_parts[@]} > 16 )); then
    echo "error: ${var_name} has too many path segments" >&2
    exit 1
  fi

  local prefix="/repos/${rel_repo}/releases/tags"
  local total_len=${#prefix}
  local tag_seg_count=0
  local raw_tag norm_tag sub sub_len
  local -a sub_parts=()
  for raw_tag in "${raw_parts[@]}"; do
    norm_tag="${raw_tag//%2F/\/}"
    norm_tag="${norm_tag//%2f/\/}"
    if [[ "$norm_tag" == /* || "$norm_tag" == */ || "$norm_tag" == *//* ]]; then
      echo "error: ${var_name} must not contain empty tag segments" >&2
      exit 1
    fi
    IFS='/' read -r -a sub_parts <<<"$norm_tag"
    tag_seg_count=$(( tag_seg_count + ${#sub_parts[@]} ))
    if (( tag_seg_count > 11 )); then
      echo "error: ${var_name} has too many path segments" >&2
      exit 1
    fi
    for sub in "${sub_parts[@]}"; do
      reject_dot_traversal "$var_name" "$sub"
      sub_len="$(decoded_segment_len "$var_name" "$sub")"
      total_len=$(( total_len + 1 + sub_len ))
    done
  done

  if (( total_len > 512 )); then
    echo "error: ${var_name} path exceeds 512 bytes" >&2
    exit 1
  fi
}

lower_ascii() {
  printf '%s' "$1" | LC_ALL=C tr '[:upper:]' '[:lower:]'
}

random_suffix() {
  local hex=""
  if [[ -r /dev/urandom ]]; then
    hex="$(od -An -N6 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n\t' || true)"
  fi
  if [[ ! "$hex" =~ ^[0-9a-f]{12}$ ]]; then
    hex="$(printf '%x-%x-%x' "$(date +%s)" "$$" "$RANDOM")"
  fi
  printf '%s' "$hex"
}

read_err() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  tr -d '\0' <"$file" | tr '\r\n' '  ' | LC_ALL=C sed -E \
    -e 's#([A-Za-z][A-Za-z0-9+.-]*://)[^[:space:]/@"'\''<>]+@#\1[REDACTED]@#g' \
    -e 's#(([Pp][Rr][Oo][Xx][Yy]-)?[Aa][Uu][Tt][Hh][Oo][Rr][Ii][Zz][Aa][Tt][Ii][Oo][Nn][[:space:]]*:?[[:space:]]+[A-Za-z]+[[:space:]]+)("[^"]*"|'\''[^'\'']*'\''|[^[:space:]"'\'',;)}]+)#\1[REDACTED]#g' \
    -e 's#((^|[^A-Za-z0-9_])[Bb][Ee][Aa][Rr][Ee][Rr][[:space:]]+)("[^"]*"|'\''[^'\'']*'\''|[^[:space:]"'\'',;)}]+)#\1[REDACTED]#g' \
    -e 's#(gh[pousr]|github_pat)_[A-Za-z0-9_-]+#[REDACTED]#g' \
    -e 's#((^|[^A-Za-z0-9_])[Pp][Aa][Ss][Ss][Ww][Oo][Rr][Dd][[:space:]]*=[[:space:]]*)("[^"]*"|'\''[^'\'']*'\''|[^[:space:]&;,"'\''<>]+)#\1[REDACTED]#g'
}

mode="auto"
skip_large=false
skip_disabled_checks=false
landing_page_disabled_flag=false

while (( $# > 0 )); do
  case "$1" in
    --public)
      mode="public"
      shift
      ;;
    --loopback)
      mode="loopback"
      shift
      ;;
    --skip-large)
      skip_large=true
      shift
      ;;
    --skip-disabled-checks)
      skip_disabled_checks=true
      shift
      ;;
    --landing-page-disabled)
      landing_page_disabled_flag=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      echo "error: unknown flag '$1'" >&2
      usage
      exit 1
      ;;
    *)
      break
      ;;
  esac
done

if (( $# != 1 )); then
  usage
  exit 1
fi

for cmd in git curl; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "error: required command '$cmd' is not installed" >&2
    exit 1
  fi
done

relay_url="${1%/}"
if [[ ! "$relay_url" =~ ^https?://[^[:space:]]+$ || "$relay_url" =~ ^https?://[^/]*@ ]]; then
  echo "error: RELAY_URL must start with http:// or https:// and must not contain userinfo" >&2
  exit 1
fi

if [[ "$mode" == "auto" ]]; then
  if [[ "$relay_url" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?$ ]]; then
    mode="loopback"
  else
    mode="public"
  fi
fi

curl_proxy_args=()
if [[ "$mode" == "loopback" ]]; then
  curl_proxy_args=(--noproxy '*')
fi

curl_timeout="${E2E_TIMEOUT:-15}"
if [[ ! "$curl_timeout" =~ ^[0-9]+$ ]] || (( curl_timeout <= 0 )); then
  echo "error: E2E_TIMEOUT must be a positive integer, got '${curl_timeout}'" >&2
  exit 1
fi

repo="${E2E_REPO:-staryxchen/gitrelay}"
large_repo="${E2E_LARGE_REPO:-golang/example}"
blocked_repo="${E2E_BLOCKED_REPO:-}"
private_repo="${E2E_PRIVATE_REPO:-}"
push_repo="${E2E_PUSH_REPO:-}"
release_url="${E2E_RELEASE_URL:-}"
archive_url="${E2E_ARCHIVE_URL:-}"
raw_url="${E2E_RAW_URL:-}"
lfs_repo="${E2E_LFS_REPO:-}"
release_metadata_repo="${E2E_RELEASE_METADATA_REPO:-}"
release_metadata_tag="${E2E_RELEASE_METADATA_TAG:-}"
landing_page="${E2E_LANDING_PAGE-true}"

if [[ "$landing_page" != "true" && "$landing_page" != "false" ]]; then
  echo "error: E2E_LANDING_PAGE must be 'true' or 'false', got '${landing_page}'" >&2
  exit 1
fi
if [[ "$landing_page_disabled_flag" == "true" ]]; then
  landing_page="false"
fi

validate_repo "E2E_REPO" "$repo"
validate_repo "E2E_LARGE_REPO" "$large_repo"
if [[ -n "$blocked_repo" ]]; then
  validate_repo "E2E_BLOCKED_REPO" "$blocked_repo"
  if [[ "$(lower_ascii "$blocked_repo")" == "$(lower_ascii "$repo")" ]]; then
    echo "error: E2E_BLOCKED_REPO must differ from E2E_REPO (${repo})" >&2
    exit 1
  fi
fi
if [[ -n "$private_repo" ]]; then
  validate_repo "E2E_PRIVATE_REPO" "$private_repo"
fi
if [[ -n "$push_repo" ]]; then
  validate_repo "E2E_PUSH_REPO" "$push_repo"
  if [[ "$(lower_ascii "$push_repo")" == "$(lower_ascii "$repo")" ]]; then
    echo "error: E2E_PUSH_REPO must differ from E2E_REPO (${repo})" >&2
    exit 1
  fi
fi
if [[ -n "$release_url" ]]; then
  validate_release_url "E2E_RELEASE_URL" "$release_url"
fi
if [[ -n "$archive_url" ]]; then
  validate_archive_url "E2E_ARCHIVE_URL" "$archive_url"
fi
if [[ -n "$raw_url" ]]; then
  validate_raw_url "E2E_RAW_URL" "$raw_url"
fi
if [[ -n "$lfs_repo" ]]; then
  validate_repo "E2E_LFS_REPO" "$lfs_repo"
fi
if [[ -n "$release_metadata_tag" && -z "$release_metadata_repo" ]]; then
  echo "error: E2E_RELEASE_METADATA_TAG requires E2E_RELEASE_METADATA_REPO to be set" >&2
  exit 1
fi
if [[ -n "$release_metadata_repo" ]]; then
  validate_repo "E2E_RELEASE_METADATA_REPO" "$release_metadata_repo"
  if [[ -n "$release_metadata_tag" ]]; then
    validate_release_metadata_tag "E2E_RELEASE_METADATA_TAG" "$release_metadata_repo" "$release_metadata_tag"
  fi
fi

export GIT_TERMINAL_PROMPT=0
unset GIT_CURL_VERBOSE GIT_TRACE_CURL GIT_TRACE_CURL_NO_DATA

tmp_dir="$(mktemp -d)"
pending_delete_dir=""
pending_delete_ref=""

delete_remote_ref() {
  local repo_dir="$1"
  local ref="$2"
  local out_file="$3"
  if [[ "$ref" != refs/heads/gitrelay-e2e-* ]]; then
    printf 'refusing to delete non-ephemeral ref: %s\n' "$ref" >"$out_file"
    return 1
  fi
  git -C "$repo_dir" push origin ":${ref}" >"$out_file" 2>&1
}

cleanup() {
  if [[ -n "$pending_delete_ref" && -d "${pending_delete_dir}/.git" ]]; then
    delete_remote_ref "$pending_delete_dir" "$pending_delete_ref" "${tmp_dir}/trap-delete.out" || true
  fi
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

pass_count=0
fail_count=0
skip_count=0

pass() {
  pass_count=$((pass_count + 1))
  printf '[PASS] %s\n' "$1"
}

fail() {
  fail_count=$((fail_count + 1))
  printf '[FAIL] %s\n' "$1" >&2
}

skip() {
  skip_count=$((skip_count + 1))
  printf '[SKIP] %s\n' "$1"
}

probe_code=""
probe_rc=0

http_probe() {
  local out_file="$1" err_file="$2" url="$3"
  shift 3
  set +e
  probe_code="$(curl -q -sS --max-time "$curl_timeout" ${curl_proxy_args[@]+"${curl_proxy_args[@]}"} ${1+"$@"} -o "$out_file" -w '%{http_code}' "$url" 2>"$err_file")"
  probe_rc=$?
  set -e
  [[ -n "$probe_code" ]] || probe_code="000"
}

http_status() {
  http_probe /dev/null /dev/null "$1"
  printf '%s' "$probe_code"
}

http_head_status() {
  http_probe /dev/null /dev/null "$1" -I
  printf '%s' "$probe_code"
}

check_download_disabled() {
  local kind="$1"
  local env_var="$2"
  local url="$3"
  local head_code get_code

  head_code="$(http_head_status "$url")"
  if [[ "$head_code" == "403" ]]; then
    pass "${kind} download disabled by default (HTTP 403)"
    return
  fi
  if [[ "$head_code" == "405" ]]; then
    get_code="$(http_status "$url")"
    if [[ "$get_code" == "403" ]]; then
      pass "${kind} download disabled by default (HTTP 403)"
    else
      fail "expected HTTP 403 for ${kind} path when ${env_var} is unset, got GET ${get_code} (after HEAD 405; if enabled on this relay, set ${env_var} or pass --skip-disabled-checks)"
    fi
    return
  fi
  fail "expected HTTP 403 for ${kind} path when ${env_var} is unset, got HEAD ${head_code} (if enabled on this relay, set ${env_var} or pass --skip-disabled-checks)"
}

now_ms() {
  local ns
  ns="$(date +%s%3N 2>/dev/null || true)"
  if [[ "$ns" =~ ^[0-9]+$ ]]; then
    printf '%s' "$ns"
  else
    printf '%s000' "$(date +%s)"
  fi
}

check_push_rejected() {
  local repo_dir="$1"
  local out_file="$2"
  local pass_msg="$3"
  local label="$4"

  if [[ ! -d "${repo_dir}/.git" ]]; then
    if [[ -n "$label" ]]; then
      fail "skipped ${label} git push check because clone failed"
    else
      fail "skipped git push check because initial clone failed"
    fi
    return
  fi

  local reject_ref
  reject_ref="refs/heads/gitrelay-e2e-should-fail-$(random_suffix)"
  if git -C "$repo_dir" push origin "HEAD:${reject_ref}" >"$out_file" 2>&1; then
    local del_out="${out_file}.delete"
    if delete_remote_ref "$repo_dir" "$reject_ref" "$del_out"; then
      fail "${label:+${label} }git push unexpectedly succeeded (deleted ${reject_ref}; if push is enabled on this relay, set E2E_PUSH_REPO or pass --skip-disabled-checks)"
    else
      fail "${label:+${label} }git push unexpectedly succeeded and cleanup delete of ${reject_ref} failed: $(read_err "$del_out") (if push is enabled on this relay, set E2E_PUSH_REPO or pass --skip-disabled-checks)"
    fi
  elif grep -qiE 'error: 400|error: 403|error: 405|disabled on this relay|unsupported GitHub path|not allowed' "$out_file"; then
    pass "$pass_msg"
  else
    fail "${label:+${label} }git push failed with unexpected reason: $(read_err "$out_file") (if push is enabled on this relay, set E2E_PUSH_REPO or pass --skip-disabled-checks)"
  fi
}

clone_403_hint() {
  local err_file="$1"
  local guidance="$2"
  if [[ -f "$err_file" ]] && grep -qiE '403|repository not allowed' "$err_file"; then
    printf ' (if this relay restricts repositories via ALLOWED_REPOS/BLOCKED_REPOS, %s)' "$guidance"
  fi
}

echo "Target: ${relay_url} (mode=${mode}, repo=${repo})"

# 1. Clone without .git and fetch --prune
t0="$(now_ms)"
head1_full=""
head1=""
if git clone --quiet "${relay_url}/https://github.com/${repo}" "${tmp_dir}/repo" 2>"${tmp_dir}/clone1.err"; then
  head1_full="$(git -C "${tmp_dir}/repo" rev-parse HEAD)"
  head1="$(git -C "${tmp_dir}/repo" rev-parse --short HEAD)"
  if git -C "${tmp_dir}/repo" fetch --prune --quiet 2>"${tmp_dir}/fetch.err"; then
    dt=$(( $(now_ms) - t0 ))
    pass "clone (no .git) + fetch --prune: HEAD=${head1} (${dt}ms)"
  else
    fail "fetch --prune failed: $(read_err "${tmp_dir}/fetch.err")"
  fi
else
  fail "clone (no .git) failed: $(read_err "${tmp_dir}/clone1.err")$(clone_403_hint "${tmp_dir}/clone1.err" "set E2E_REPO to an allowlisted OWNER/REPO")"
fi

# 2. Clone with .git suffix
t0="$(now_ms)"
if git clone --quiet "${relay_url}/https://github.com/${repo}.git" "${tmp_dir}/repo-dotgit" 2>"${tmp_dir}/clone2.err"; then
  head2_full="$(git -C "${tmp_dir}/repo-dotgit" rev-parse HEAD)"
  head2="$(git -C "${tmp_dir}/repo-dotgit" rev-parse --short HEAD)"
  dt=$(( $(now_ms) - t0 ))
  if [[ -z "$head1_full" || "$head1_full" == "$head2_full" ]]; then
    pass "clone (.git): HEAD=${head2} (${dt}ms)"
  elif git -C "${tmp_dir}/repo-dotgit" merge-base --is-ancestor "$head1_full" "$head2_full" 2>/dev/null; then
    pass "clone (.git): HEAD=${head2} (advanced from ${head1}, ${dt}ms)"
  else
    fail "clone (.git) HEAD unrelated to initial clone: ${head2} vs ${head1}"
  fi
else
  fail "clone (.git) failed: $(read_err "${tmp_dir}/clone2.err")$(clone_403_hint "${tmp_dir}/clone2.err" "set E2E_REPO to an allowlisted OWNER/REPO")"
fi

# 3. Shallow streaming clone of larger multi-branch repo
if [[ "$skip_large" == "false" ]]; then
  t0="$(now_ms)"
  if git clone --depth=1 --quiet "${relay_url}/https://github.com/${large_repo}" "${tmp_dir}/large" 2>"${tmp_dir}/large.err"; then
    large_head="$(git -C "${tmp_dir}/large" rev-parse --short HEAD)"
    dt=$(( $(now_ms) - t0 ))
    pass "shallow clone (${large_repo}): HEAD=${large_head} (${dt}ms)"
  else
    fail "shallow clone (${large_repo}) failed: $(read_err "${tmp_dir}/large.err")$(clone_403_hint "${tmp_dir}/large.err" "set E2E_LARGE_REPO to an allowlisted OWNER/REPO or pass --skip-large")"
  fi
else
  skip "shallow clone (${large_repo}) (--skip-large)"
fi

# 4. Internal endpoints (/healthz and /metrics)
if [[ "$mode" == "public" ]]; then
  hz_code="$(http_status "${relay_url}/healthz")"
  mt_code="$(http_status "${relay_url}/metrics")"
  if [[ "$hz_code" == "404" && "$mt_code" == "404" ]]; then
    pass "internal endpoints hidden on public URL (/healthz=404, /metrics=404)"
  else
    fail "expected /healthz=404 and /metrics=404 on public URL, got /healthz=${hz_code} /metrics=${mt_code}"
  fi
else
  hz_body_file="${tmp_dir}/healthz.body"
  hz_err="${tmp_dir}/healthz.err"
  http_probe "$hz_body_file" "$hz_err" "${relay_url}/healthz"
  hz_code="$probe_code"
  hz_rc="$probe_rc"
  hz_body="$(tr -d '\r' <"$hz_body_file" 2>/dev/null || true)"

  mt_body_file="${tmp_dir}/metrics.body"
  mt_err="${tmp_dir}/metrics.err"
  http_probe "$mt_body_file" "$mt_err" "${relay_url}/metrics"
  mt_code="$probe_code"
  mt_rc="$probe_rc"

  if [[ "$hz_code" == "200" ]] && (( hz_rc == 0 )) && [[ "$hz_body" == "ok" ]] \
    && [[ "$mt_code" == "200" ]] && (( mt_rc == 0 )) && [[ -f "$mt_body_file" ]] && grep -q '^gitrelay_requests_total ' "$mt_body_file"; then
    pass "internal endpoints healthy on loopback (/healthz=ok, /metrics valid)"
  else
    hz_err_msg="$(read_err "$hz_err")"
    mt_err_msg="$(read_err "$mt_err")"
    fail "loopback /healthz or /metrics check failed: /healthz=HTTP ${hz_code} (rc=${hz_rc}${hz_err_msg:+, err=${hz_err_msg}}) /metrics=HTTP ${mt_code} (rc=${mt_rc}${mt_err_msg:+, err=${mt_err_msg}})"
  fi
fi

# 5. Reject HTTP CONNECT tunnel and disallowed HTTP methods
connect_out="${tmp_dir}/connect.err"
http_probe /dev/null "$connect_out" "${relay_url}/github.com:443" --http1.1 -X CONNECT
if [[ "$probe_code" == "405" || "$probe_code" == "400" || "$probe_code" == "403" ]]; then
  pass "HTTP CONNECT rejected (HTTP ${probe_code})"
elif (( probe_rc != 0 )) && grep -qiE 'PROTOCOL_ERROR|405|400' "$connect_out"; then
  pass "HTTP CONNECT rejected at protocol layer (curl exit ${probe_rc})"
else
  fail "HTTP CONNECT unexpected result: code=${probe_code} rc=${probe_rc} err=$(read_err "$connect_out")"
fi

put_hdr="${tmp_dir}/put.hdr"
put_err="${tmp_dir}/put.err"
http_probe /dev/null "$put_err" "${relay_url}/" -X PUT -D "$put_hdr"
put_allow="$(tr -d '\r' <"$put_hdr" 2>/dev/null | awk 'tolower($1)=="allow:" { sub(/^[^:]*:[[:space:]]*/, ""); sub(/[[:space:]]+$/, ""); print; exit }' || true)"
if [[ "$probe_code" == "405" ]] && (( probe_rc == 0 )) && [[ -n "$put_allow" ]]; then
  pass "HTTP PUT rejected (HTTP 405, Allow: ${put_allow})"
elif [[ "$probe_code" == "405" ]] && (( probe_rc == 0 )); then
  fail "HTTP PUT rejected with HTTP 405 but missing Allow header"
else
  put_err_msg="$(read_err "$put_err")"
  fail "HTTP PUT unexpected result: expected HTTP 405 with Allow header, got HTTP ${probe_code} (rc=${probe_rc})${put_err_msg:+ ${put_err_msg}}"
fi

# 5b. Landing page (GET /)
landing_hdr="${tmp_dir}/landing.hdr"
landing_body="${tmp_dir}/landing.txt"
landing_err="${tmp_dir}/landing.err"
http_probe "$landing_body" "$landing_err" "${relay_url}/" -D "$landing_hdr"
if [[ "$landing_page" == "true" ]]; then
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) \
    && [[ -f "$landing_hdr" ]] && tr -d '\r' <"$landing_hdr" | grep -qiE '^content-type:[[:space:]]*text/plain([[:space:]]*;.*)?$' \
    && [[ -f "$landing_body" ]] && tr -d '\r' <"$landing_body" | grep -q '^service: gitrelay$' \
    && tr -d '\r' <"$landing_body" | grep -q '^capabilities:$'; then
    pass "landing page (GET /): HTTP 200, text/plain capability summary"
  else
    fail "landing page (GET /) failed: expected HTTP 200 text/plain with service/capabilities markers, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$landing_err") (if ENABLE_LANDING_PAGE=false on this relay, set E2E_LANDING_PAGE=false or pass --landing-page-disabled)"
  fi
else
  if [[ "$probe_code" == "400" ]] && (( probe_rc == 0 )); then
    pass "landing page disabled (GET /): HTTP 400"
  else
    fail "expected HTTP 400 for disabled landing page (GET /), got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$landing_err")"
  fi
fi

# 6. Reject default-disabled archive, release, raw, Git LFS, and release metadata paths when corresponding E2E_* overrides are unset
if [[ "$skip_disabled_checks" == "false" ]]; then
  if [[ -z "$archive_url" ]]; then
    check_download_disabled \
      "archive" \
      "E2E_ARCHIVE_URL" \
      "${relay_url}/https://github.com/${repo}/archive/refs/heads/main.tar.gz"
  fi
  if [[ -z "$release_url" ]]; then
    check_download_disabled \
      "release" \
      "E2E_RELEASE_URL" \
      "${relay_url}/https://github.com/${repo}/releases/latest/download/SHA256SUMS"
  fi
  if [[ -z "$raw_url" ]]; then
    check_download_disabled \
      "raw" \
      "E2E_RAW_URL" \
      "${relay_url}/https://raw.githubusercontent.com/${repo}/main/README.md"
  fi
  if [[ -z "$lfs_repo" ]]; then
    lfs_def_err="${tmp_dir}/lfs-default.err"
    http_probe /dev/null "$lfs_def_err" "${relay_url}/https://github.com/${repo}.git/info/lfs/objects/batch" \
      -X POST \
      -H 'Accept: application/vnd.git-lfs+json' \
      -H 'Content-Type: application/vnd.git-lfs+json' \
      --data '{"operation":"download","transfers":["basic"],"objects":[]}'
    if [[ "$probe_code" == "403" ]]; then
      pass "git lfs disabled by default (HTTP 403)"
    else
      lfs_def_err_msg="$(read_err "$lfs_def_err")"
      fail "expected HTTP 403 for lfs batch path when E2E_LFS_REPO is unset, got ${probe_code}${lfs_def_err_msg:+ ${lfs_def_err_msg}} (if enabled on this relay, set E2E_LFS_REPO or pass --skip-disabled-checks)"
    fi
  fi
  if [[ -z "$release_metadata_repo" ]]; then
    check_download_disabled \
      "release metadata" \
      "E2E_RELEASE_METADATA_REPO" \
      "${relay_url}/https://api.github.com/repos/${repo}/releases/latest"
  fi
else
  skip "default-disabled feature checks (--skip-disabled-checks)"
fi

# 7. Read-only boundary (git push rejected) when E2E_PUSH_REPO is unset
if [[ "$skip_disabled_checks" == "false" && -z "$push_repo" ]]; then
  check_push_rejected \
    "${tmp_dir}/repo" \
    "${tmp_dir}/push.out" \
    "read-only boundary enforced (git push rejected)" \
    ""
elif [[ -z "$push_repo" ]]; then
  skip "read-only push rejection check (--skip-disabled-checks)"
fi

# 8. Optional private repo check (unauthenticated 401 probe, clone, fetch, optional read-only push check)
if [[ -n "$private_repo" ]]; then
  priv_probe_url="${relay_url}/https://github.com/${private_repo}.git/info/refs?service=git-upload-pack"
  priv_headers="${tmp_dir}/private-probe.hdr"
  priv_probe_err="${tmp_dir}/private-probe.err"
  http_probe /dev/null "$priv_probe_err" "$priv_probe_url" -D "$priv_headers"
  if [[ "$probe_code" == "401" ]] && (( probe_rc == 0 )) && [[ -f "$priv_headers" ]] && tr -d '\r' <"$priv_headers" | grep -qiE '^www-authenticate:[[:space:]]*[^[:space:]]'; then
    pass "private repo unauthenticated probe (${private_repo}): HTTP 401 with WWW-Authenticate"
  elif [[ "$probe_code" == "401" ]] && (( probe_rc == 0 )); then
    fail "private repo unauthenticated probe (${private_repo}): HTTP 401 missing WWW-Authenticate header"
  else
    fail "private repo unauthenticated probe (${private_repo}): expected HTTP 401 with WWW-Authenticate, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$priv_probe_err")"
  fi

  t0="$(now_ms)"
  priv_dir="${tmp_dir}/private-repo"
  if git clone --depth=1 --quiet "${relay_url}/https://github.com/${private_repo}" "$priv_dir" 2>"${tmp_dir}/priv-clone.err"; then
    priv_head="$(git -C "$priv_dir" rev-parse --short HEAD)"
    if git -C "$priv_dir" fetch --prune --quiet 2>"${tmp_dir}/priv-fetch.err"; then
      dt=$(( $(now_ms) - t0 ))
      pass "private repo clone (--depth=1) + fetch --prune (${private_repo}): HEAD=${priv_head} (${dt}ms)"
    else
      fail "private repo fetch --prune (${private_repo}) failed: $(read_err "${tmp_dir}/priv-fetch.err")"
    fi
  else
    fail "private repo clone (${private_repo}) failed: $(read_err "${tmp_dir}/priv-clone.err")"
  fi

  if [[ "$skip_disabled_checks" == "false" && -z "$push_repo" ]]; then
    check_push_rejected \
      "$priv_dir" \
      "${tmp_dir}/priv-push.out" \
      "private repo read-only boundary enforced (${private_repo}, git push rejected)" \
      "private repo (${private_repo})"
  elif [[ -z "$push_repo" ]]; then
    skip "private repo read-only push rejection check (${private_repo}) (--skip-disabled-checks)"
  fi
else
  skip "private repo checks (E2E_PRIVATE_REPO unset)"
fi

# 9. Optional git push check (clone, local commit, push ephemeral branch, fetch verify, delete)
if [[ -n "$push_repo" ]]; then
  t0="$(now_ms)"
  push_dir="${tmp_dir}/push-repo"
  push_branch="gitrelay-e2e-$(random_suffix)"
  push_ref="refs/heads/${push_branch}"
  push_clone_err="${tmp_dir}/push-clone.err"
  push_commit_err="${tmp_dir}/push-commit.err"
  push_out="${tmp_dir}/push-ephemeral.out"
  push_fetch_err="${tmp_dir}/push-fetch.err"
  push_del_out="${tmp_dir}/push-delete.out"

  if ! git clone --depth=1 --quiet "${relay_url}/https://github.com/${push_repo}" "$push_dir" 2>"$push_clone_err"; then
    fail "push check clone (${push_repo}) failed: $(read_err "$push_clone_err")"
  elif ! git -C "$push_dir" \
    -c user.name="gitrelay-e2e" \
    -c user.email="gitrelay-e2e@example.invalid" \
    -c author.name="gitrelay-e2e" \
    -c author.email="gitrelay-e2e@example.invalid" \
    -c committer.name="gitrelay-e2e" \
    -c committer.email="gitrelay-e2e@example.invalid" \
    -c commit.gpgsign=false \
    -c core.hooksPath=/dev/null \
    commit --allow-empty --no-gpg-sign --quiet -m "gitrelay e2e push check" 2>"$push_commit_err"; then
    fail "push check local commit (${push_repo}) failed: $(read_err "$push_commit_err")"
  else
    pushed_oid="$(git -C "$push_dir" rev-parse HEAD)"
    pending_delete_dir="$push_dir"
    pending_delete_ref="$push_ref"
    if ! git -C "$push_dir" push origin "HEAD:${push_ref}" >"$push_out" 2>&1; then
      fail "push ephemeral branch (${push_repo} ${push_branch}) failed: $(read_err "$push_out")"
    else
      pass "push ephemeral branch (${push_repo}): ${push_branch} (${pushed_oid:0:7})"

      if git -C "$push_dir" fetch --quiet origin "+${push_ref}:refs/remotes/origin/${push_branch}" 2>"$push_fetch_err"; then
        fetched_oid="$(git -C "$push_dir" rev-parse --verify "refs/remotes/origin/${push_branch}" 2>/dev/null || true)"
        if [[ "$fetched_oid" == "$pushed_oid" ]]; then
          pass "fetch ephemeral branch (${push_repo}): ${push_branch} verified"
        else
          fail "fetch ephemeral branch (${push_repo}): ${push_branch} missing or mismatched OID"
        fi
      else
        fail "fetch ephemeral branch (${push_repo}): ${push_branch} failed: $(read_err "$push_fetch_err")"
      fi

      if delete_remote_ref "$push_dir" "$push_ref" "$push_del_out"; then
        pending_delete_ref=""
        pending_delete_dir=""
        dt=$(( $(now_ms) - t0 ))
        pass "delete ephemeral branch (${push_repo}): ${push_branch} (${dt}ms)"
      else
        fail "delete ephemeral branch (${push_repo}): ${push_branch} failed: $(read_err "$push_del_out")"
      fi
    fi
  fi
else
  skip "git push checks (E2E_PUSH_REPO unset)"
fi

# 10. Optional public release asset download check (server-side redirect, HEAD, Range 206, query rejection)
if [[ -n "$release_url" ]]; then
  rel_target="${relay_url}/${release_url}"
  rel_head_hdr="${tmp_dir}/release-head.hdr"
  rel_head_err="${tmp_dir}/release-head.err"
  t0="$(now_ms)"
  http_probe /dev/null "$rel_head_err" "$rel_target" -I -D "$rel_head_hdr"
  rel_cl="$(tr -d '\r' <"$rel_head_hdr" 2>/dev/null | awk 'tolower($1)=="content-length:" { print $2; exit }' || true)"
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && [[ "$rel_cl" =~ ^[0-9]+$ ]] && (( rel_cl > 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "release HEAD (server-side redirect): HTTP 200, Content-Length=${rel_cl} (${dt}ms)"
  else
    fail "release HEAD failed: expected HTTP 200 with Content-Length > 0, got HTTP ${probe_code} (rc=${probe_rc}, cl=${rel_cl:-none}) $(read_err "$rel_head_err")"
  fi

  rel_range_hdr="${tmp_dir}/release-range.hdr"
  rel_range_body="${tmp_dir}/release-range.bin"
  rel_range_err="${tmp_dir}/release-range.err"
  t0="$(now_ms)"
  http_probe "$rel_range_body" "$rel_range_err" "$rel_target" -H 'Range: bytes=0-63' -D "$rel_range_hdr"
  rel_range_bytes="$(wc -c <"$rel_range_body" 2>/dev/null | tr -d ' ' || echo 0)"
  if [[ "$probe_code" == "206" ]] && (( probe_rc == 0 )) && (( rel_range_bytes > 0 && rel_range_bytes <= 64 )) \
    && tr -d '\r' <"$rel_range_hdr" | grep -qiE '^content-range:[[:space:]]*bytes[[:space:]]+0-'; then
    dt=$(( $(now_ms) - t0 ))
    pass "release Range GET: HTTP 206, ${rel_range_bytes} bytes (${dt}ms)"
  else
    fail "release Range GET failed: expected HTTP 206 with Content-Range, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${rel_range_bytes}) $(read_err "$rel_range_err")"
  fi

  rel_query_code="$(http_status "${rel_target}?extra=1")"
  if [[ "$rel_query_code" == "400" ]]; then
    pass "release query parameter rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for release URL with query, got ${rel_query_code}"
  fi
else
  skip "release asset download checks (E2E_RELEASE_URL unset)"
fi

# 11. Optional public archive download check (server-side redirect, HEAD, streamed GET, query rejection)
if [[ -n "$archive_url" ]]; then
  arc_target="${relay_url}/${archive_url}"
  arc_head_hdr="${tmp_dir}/archive-head.hdr"
  arc_head_err="${tmp_dir}/archive-head.err"
  t0="$(now_ms)"
  http_probe /dev/null "$arc_head_err" "$arc_target" -I -D "$arc_head_hdr"
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && tr -d '\r' <"$arc_head_hdr" | grep -qiE '^content-disposition:[[:space:]]*attachment'; then
    dt=$(( $(now_ms) - t0 ))
    pass "archive HEAD (server-side redirect): HTTP 200 (${dt}ms)"
  else
    fail "archive HEAD failed: expected HTTP 200 with Content-Disposition, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$arc_head_err")"
  fi

  arc_body="${tmp_dir}/archive.bin"
  arc_get_err="${tmp_dir}/archive-get.err"
  t0="$(now_ms)"
  http_probe "$arc_body" "$arc_get_err" "$arc_target"
  arc_bytes="$(wc -c <"$arc_body" 2>/dev/null | tr -d ' ' || echo 0)"
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && (( arc_bytes > 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "archive GET (server-side redirect): HTTP 200, ${arc_bytes} bytes (${dt}ms)"
  else
    fail "archive GET failed: expected HTTP 200 with non-empty body, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${arc_bytes}) $(read_err "$arc_get_err")"
  fi

  arc_query_code="$(http_status "${arc_target}?extra=1")"
  if [[ "$arc_query_code" == "400" ]]; then
    pass "archive query parameter rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for archive URL with query, got ${arc_query_code}"
  fi
else
  skip "archive download checks (E2E_ARCHIVE_URL unset)"
fi

# 12. Optional read-only Git LFS check (upload 403, query 400, download batch rewrite, and object streaming)
if [[ -n "$lfs_repo" ]]; then
  lfs_batch_url="${relay_url}/https://github.com/${lfs_repo}.git/info/lfs/objects/batch"

  lfs_up_err="${tmp_dir}/lfs-upload.err"
  http_probe /dev/null "$lfs_up_err" "$lfs_batch_url" \
    -X POST \
    -H 'Accept: application/vnd.git-lfs+json' \
    -H 'Content-Type: application/vnd.git-lfs+json' \
    --data '{"operation":"upload","transfers":["basic"],"objects":[{"oid":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","size":0}]}'
  if [[ "$probe_code" == "403" ]] && (( probe_rc == 0 )); then
    pass "lfs upload batch rejected (${lfs_repo}): HTTP 403"
  else
    fail "lfs upload batch (${lfs_repo}): expected HTTP 403, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$lfs_up_err")"
  fi

  lfs_q_err="${tmp_dir}/lfs-query.err"
  http_probe /dev/null "$lfs_q_err" "${lfs_batch_url}?extra=1" \
    -X POST \
    -H 'Accept: application/vnd.git-lfs+json' \
    -H 'Content-Type: application/vnd.git-lfs+json' \
    --data '{"operation":"download","transfers":["basic"],"objects":[]}'
  if [[ "$probe_code" == "400" ]] && (( probe_rc == 0 )); then
    pass "lfs batch query parameter rejected (${lfs_repo}): HTTP 400"
  else
    fail "lfs batch query parameter (${lfs_repo}): expected HTTP 400, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$lfs_q_err")"
  fi

  lfs_dir="${tmp_dir}/lfs-repo"
  lfs_clone_err="${tmp_dir}/lfs-clone.err"
  if ! GIT_LFS_SKIP_SMUDGE=1 git clone --depth=1 --quiet "${relay_url}/https://github.com/${lfs_repo}" "$lfs_dir" 2>"$lfs_clone_err"; then
    fail "lfs repo clone (${lfs_repo}) failed: $(read_err "$lfs_clone_err")"
  else
    lfs_oid=""
    lfs_size=""
    while IFS= read -r -d '' rel_path; do
      file_path="${lfs_dir}/${rel_path}"
      [[ -f "$file_path" && ! -L "$file_path" ]] || continue
      file_bytes="$(wc -c <"$file_path" 2>/dev/null | tr -d ' ' || echo 0)"
      (( file_bytes > 0 && file_bytes <= 1024 )) || continue
      ptr_info="$(awk '
        { sub(/\r$/, "") }
        NR == 1 && $0 == "version https://git-lfs.github.com/spec/v1" { ver = 1; next }
        /^oid sha256:[0-9a-f]+$/ && length($0) == 75 { oid = substr($0, 12); next }
        /^size [0-9]+$/ { sz = substr($0, 6); next }
        END {
          if (ver && oid != "" && sz != "") {
            printf "%s %s\n", oid, sz
          }
        }
      ' "$file_path" 2>/dev/null || true)"
      if [[ -n "$ptr_info" ]]; then
        read -r lfs_oid lfs_size <<< "$ptr_info"
        break
      fi
    done < <(git -C "$lfs_dir" ls-files -z)

    if [[ -z "$lfs_oid" || -z "$lfs_size" ]]; then
      fail "lfs repo (${lfs_repo}) contains no Git LFS pointer files at HEAD"
    else
      lfs_batch_body="${tmp_dir}/lfs-batch.json"
      lfs_batch_err="${tmp_dir}/lfs-batch.err"
      t0="$(now_ms)"
      http_probe "$lfs_batch_body" "$lfs_batch_err" "$lfs_batch_url" \
        -X POST \
        -H 'Accept: application/vnd.git-lfs+json' \
        -H 'Content-Type: application/vnd.git-lfs+json' \
        --data "{\"operation\":\"download\",\"transfers\":[\"basic\"],\"objects\":[{\"oid\":\"${lfs_oid}\",\"size\":${lfs_size}}]}"
      if [[ "$probe_code" != "200" ]] || (( probe_rc != 0 )); then
        fail "lfs download batch (${lfs_repo}) failed: expected HTTP 200, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$lfs_batch_err")"
      else
        dt=$(( $(now_ms) - t0 ))
        lfs_href="$(awk '
          { raw = raw $0 }
          END {
            if (match(raw, /"download"[[:space:]]*:[[:space:]]*\{([^{}]|\{[^{}]*\})*"href"[[:space:]]*:[[:space:]]*"[^"]+"/)) {
              seg = substr(raw, RSTART, RLENGTH)
              sub(/.*"href"[[:space:]]*:[[:space:]]*"/, "", seg)
              sub(/"$/, "", seg)
              gsub(/\\u0026/, "\\&", seg)
              gsub(/\\u003[dD]/, "=", seg)
              gsub(/\\\//, "/", seg)
              printf "%s", seg
            }
          }
        ' "$lfs_batch_body")"
        relay_host="${relay_url#http://}"
        relay_host="${relay_host#https://}"
        relay_host="${relay_host%%/*}"
        expected_href_prefix="https://${relay_host}/https://"
        if [[ "$(lower_ascii "$relay_url")" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/|$) ]]; then
          expected_href_prefix="http://${relay_host}/https://"
        fi
        if [[ -z "$lfs_href" || "$lfs_href" != "${expected_href_prefix}"* ]]; then
          fail "lfs download batch (${lfs_repo}): missing or non-rewritten download href in response"
        else
          lfs_upstream_host="${lfs_href#"${expected_href_prefix}"}"
          lfs_upstream_host="${lfs_upstream_host%%/*}"
          if [[ -z "$lfs_upstream_host" || ! "$lfs_upstream_host" =~ ^[A-Za-z0-9.-]+$ || "$lfs_href" != "${expected_href_prefix}${lfs_upstream_host}/"* ]]; then
            fail "lfs download batch (${lfs_repo}): invalid rewritten storage host '${lfs_upstream_host}'"
          else
            pass "lfs download batch (${lfs_repo}): HTTP 200, href rewritten via relay (${lfs_upstream_host}, ${dt}ms)"
            lfs_dl_body="${tmp_dir}/lfs-object.bin"
            lfs_dl_err="${tmp_dir}/lfs-object.err"
            t0="$(now_ms)"
            http_probe "$lfs_dl_body" "$lfs_dl_err" "$lfs_href" -H 'Range: bytes=0-63'
            lfs_dl_bytes="$(wc -c <"$lfs_dl_body" 2>/dev/null | tr -d ' ' || echo 0)"
            if (( probe_rc == 0 )) && {
              { [[ "$probe_code" == "206" ]] && (( lfs_dl_bytes > 0 && lfs_dl_bytes <= 64 )); } \
              || { [[ "$probe_code" == "200" ]] && (( lfs_dl_bytes > 0 || lfs_size == 0 )); }
            }; then
              dt=$(( $(now_ms) - t0 ))
              pass "lfs object download (${lfs_repo}): HTTP ${probe_code}, ${lfs_dl_bytes} bytes (${dt}ms)"
            else
              lfs_dl_err_msg="$(read_err "$lfs_dl_err")"
              fail "lfs object download (${lfs_repo}) failed: expected HTTP 206 or 200, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${lfs_dl_bytes})${lfs_dl_err_msg:+ ${lfs_dl_err_msg}}"
            fi
          fi
        fi
      fi
    fi
  fi
else
  skip "git lfs checks (E2E_LFS_REPO unset)"
fi

# 13. Optional public read-only Release/Tag metadata API check (HEAD/GET 200, ETag 304, tags pagination Link, disallowed path/query 400)
if [[ -n "$release_metadata_repo" ]]; then
  rmeta_latest_url="${relay_url}/https://api.github.com/repos/${release_metadata_repo}/releases/latest"
  rmeta_tags_url="${relay_url}/https://api.github.com/repos/${release_metadata_repo}/tags?per_page=1&page=1"
  rmeta_bad_path_url="${relay_url}/https://api.github.com/repos/${release_metadata_repo}/issues"
  rmeta_bad_query_url="${rmeta_latest_url}?extra=1"

  rmeta_head_err="${tmp_dir}/rmeta-head.err"
  t0="$(now_ms)"
  http_probe /dev/null "$rmeta_head_err" "$rmeta_latest_url" -I
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "release metadata HEAD (${release_metadata_repo}): HTTP 200 (${dt}ms)"
  else
    fail "release metadata HEAD (${release_metadata_repo}) failed: expected HTTP 200, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$rmeta_head_err")"
  fi

  rmeta_latest_hdr="${tmp_dir}/rmeta-latest.hdr"
  rmeta_latest_body="${tmp_dir}/rmeta-latest.json"
  rmeta_latest_err="${tmp_dir}/rmeta-latest.err"
  t0="$(now_ms)"
  http_probe "$rmeta_latest_body" "$rmeta_latest_err" "$rmeta_latest_url" -D "$rmeta_latest_hdr"
  rmeta_latest_bytes="$(wc -c <"$rmeta_latest_body" 2>/dev/null | tr -d ' ' || echo 0)"
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && (( rmeta_latest_bytes > 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "release metadata GET latest (${release_metadata_repo}): HTTP 200, ${rmeta_latest_bytes} bytes (${dt}ms)"

    rmeta_etag="$(tr -d '\r' <"$rmeta_latest_hdr" 2>/dev/null | awk 'tolower($1)=="etag:" { sub(/^[^:]*:[[:space:]]*/, ""); sub(/[[:space:]]+$/, ""); print; exit }' || true)"
    if [[ -n "$rmeta_etag" ]]; then
      rmeta_304_body="${tmp_dir}/rmeta-304.body"
      rmeta_304_err="${tmp_dir}/rmeta-304.err"
      t0="$(now_ms)"
      http_probe "$rmeta_304_body" "$rmeta_304_err" "$rmeta_latest_url" -H "If-None-Match: ${rmeta_etag}"
      rmeta_304_bytes="$(wc -c <"$rmeta_304_body" 2>/dev/null | tr -d ' ' || echo 0)"
      if [[ "$probe_code" == "304" ]] && (( probe_rc == 0 )) && (( rmeta_304_bytes == 0 )); then
        dt=$(( $(now_ms) - t0 ))
        pass "release metadata conditional GET (${release_metadata_repo}): HTTP 304 Not Modified (${dt}ms)"
      else
        rmeta_304_err_msg="$(read_err "$rmeta_304_err")"
        fail "release metadata conditional GET (${release_metadata_repo}) failed: expected HTTP 304 with empty body, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${rmeta_304_bytes})${rmeta_304_err_msg:+ ${rmeta_304_err_msg}}"
      fi
    else
      fail "release metadata conditional GET (${release_metadata_repo}) failed: missing ETag header in releases/latest response"
    fi
  else
    fail "release metadata GET latest (${release_metadata_repo}) failed: expected HTTP 200 with non-empty body, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${rmeta_latest_bytes}) $(read_err "$rmeta_latest_err")"
  fi

  rmeta_tags_hdr="${tmp_dir}/rmeta-tags.hdr"
  rmeta_tags_body="${tmp_dir}/rmeta-tags.json"
  rmeta_tags_err="${tmp_dir}/rmeta-tags.err"
  t0="$(now_ms)"
  http_probe "$rmeta_tags_body" "$rmeta_tags_err" "$rmeta_tags_url" -D "$rmeta_tags_hdr"
  rmeta_tags_bytes="$(wc -c <"$rmeta_tags_body" 2>/dev/null | tr -d ' ' || echo 0)"
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && (( rmeta_tags_bytes > 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "release metadata GET tags (${release_metadata_repo}): HTTP 200, ${rmeta_tags_bytes} bytes (${dt}ms)"

    rmeta_link="$(tr -d '\r' <"$rmeta_tags_hdr" 2>/dev/null | awk 'tolower($1)=="link:" { sub(/^[^:]*:[[:space:]]*/, ""); sub(/[[:space:]]+$/, ""); print; exit }' || true)"
    if [[ -n "$rmeta_link" ]]; then
      if grep -qi 'rel=' <<<"$rmeta_link"; then
        pass "release metadata tags pagination (${release_metadata_repo}): Link header present"
      else
        fail "release metadata tags pagination (${release_metadata_repo}) failed: Link header missing rel= (${rmeta_link})"
      fi
    else
      skip "release metadata tags pagination (${release_metadata_repo}): no Link header returned (repo may have <= 1 tag)"
    fi
  else
    fail "release metadata GET tags (${release_metadata_repo}) failed: expected HTTP 200 with non-empty body, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${rmeta_tags_bytes}) $(read_err "$rmeta_tags_err")"
  fi

  if [[ -n "$release_metadata_tag" ]]; then
    rmeta_tag_url="${relay_url}/https://api.github.com/repos/${release_metadata_repo}/releases/tags/${release_metadata_tag}"
    rmeta_tag_body="${tmp_dir}/rmeta-tag.json"
    rmeta_tag_err="${tmp_dir}/rmeta-tag.err"
    t0="$(now_ms)"
    http_probe "$rmeta_tag_body" "$rmeta_tag_err" "$rmeta_tag_url"
    rmeta_tag_bytes="$(wc -c <"$rmeta_tag_body" 2>/dev/null | tr -d ' ' || echo 0)"
    if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )) && (( rmeta_tag_bytes > 0 )); then
      dt=$(( $(now_ms) - t0 ))
      pass "release metadata GET tag (${release_metadata_repo} ${release_metadata_tag}): HTTP 200, ${rmeta_tag_bytes} bytes (${dt}ms)"
    else
      fail "release metadata GET tag (${release_metadata_repo} ${release_metadata_tag}) failed: expected HTTP 200 with non-empty body, got HTTP ${probe_code} (rc=${probe_rc}, bytes=${rmeta_tag_bytes}) $(read_err "$rmeta_tag_err")"
    fi
  else
    skip "release metadata tag lookup (${release_metadata_repo}) (E2E_RELEASE_METADATA_TAG unset)"
  fi

  rmeta_bad_tag_url="${relay_url}/https://api.github.com/repos/${release_metadata_repo}/releases/tags/v1%2F..%2Fv2"
  rmeta_bad_tag_code="$(http_status "$rmeta_bad_tag_url")"
  if [[ "$rmeta_bad_tag_code" == "400" ]]; then
    pass "release metadata traversal tag rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for release metadata traversal tag, got ${rmeta_bad_tag_code}"
  fi

  rmeta_bad_path_code="$(http_status "$rmeta_bad_path_url")"
  if [[ "$rmeta_bad_path_code" == "400" ]]; then
    pass "release metadata disallowed API path rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for disallowed API path, got ${rmeta_bad_path_code}"
  fi

  rmeta_bad_query_code="$(http_status "$rmeta_bad_query_url")"
  if [[ "$rmeta_bad_query_code" == "400" ]]; then
    pass "release metadata disallowed query parameter rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for release metadata URL with query, got ${rmeta_bad_query_code}"
  fi
else
  skip "release metadata checks (E2E_RELEASE_METADATA_REPO unset)"
fi

# 14. Optional public raw file download check (HEAD, GET/Range, query rejection)
if [[ -n "$raw_url" ]]; then
  raw_target="${relay_url}/${raw_url}"
  raw_head_err="${tmp_dir}/raw-head.err"
  t0="$(now_ms)"
  http_probe /dev/null "$raw_head_err" "$raw_target" -I
  if [[ "$probe_code" == "200" ]] && (( probe_rc == 0 )); then
    dt=$(( $(now_ms) - t0 ))
    pass "raw HEAD: HTTP 200 (${dt}ms)"
  else
    fail "raw HEAD failed: expected HTTP 200, got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$raw_head_err")"
  fi

  raw_get_hdr="${tmp_dir}/raw-get.hdr"
  raw_get_body="${tmp_dir}/raw-get.bin"
  raw_get_err="${tmp_dir}/raw-get.err"
  t0="$(now_ms)"
  http_probe "$raw_get_body" "$raw_get_err" "$raw_target" -H 'Range: bytes=0-63' -D "$raw_get_hdr"
  raw_bytes="$(wc -c <"$raw_get_body" 2>/dev/null | tr -d ' ' || echo 0)"
  if (( probe_rc == 0 )) && {
    { [[ "$probe_code" == "206" ]] && (( raw_bytes > 0 && raw_bytes <= 64 )) && [[ -f "$raw_get_hdr" ]] && tr -d '\r' <"$raw_get_hdr" | grep -qiE '^content-range:[[:space:]]*bytes[[:space:]]+0-'; } \
    || { [[ "$probe_code" == "200" ]] && (( raw_bytes > 0 )); }
  }; then
    dt=$(( $(now_ms) - t0 ))
    pass "raw GET: HTTP ${probe_code}, ${raw_bytes} bytes (${dt}ms)"
  else
    fail "raw GET failed: expected HTTP 200 (non-empty) or HTTP 206 (with Content-Range), got HTTP ${probe_code} (rc=${probe_rc}, bytes=${raw_bytes}) $(read_err "$raw_get_err")"
  fi

  raw_query_code="$(http_status "${raw_target}?extra=1")"
  if [[ "$raw_query_code" == "400" ]]; then
    pass "raw query parameter rejected (HTTP 400)"
  else
    fail "expected HTTP 400 for raw URL with query, got ${raw_query_code}"
  fi
else
  skip "raw file download checks (E2E_RAW_URL unset)"
fi

# 15. Optional repository policy rejection check (E2E_BLOCKED_REPO -> HTTP 403 "repository not allowed")
if [[ -n "$blocked_repo" ]]; then
  blocked_probe_url="${relay_url}/https://github.com/${blocked_repo}.git/info/refs?service=git-upload-pack"
  blocked_body="${tmp_dir}/blocked-repo.body"
  blocked_err="${tmp_dir}/blocked-repo.err"
  http_probe "$blocked_body" "$blocked_err" "$blocked_probe_url"
  if [[ "$probe_code" == "403" ]] && (( probe_rc == 0 )) && [[ -f "$blocked_body" ]] && tr -d '\r' <"$blocked_body" | grep -q 'repository not allowed'; then
    pass "blocked repo rejected (${blocked_repo}): HTTP 403 repository not allowed"
  elif [[ "$probe_code" == "403" ]] && (( probe_rc == 0 )); then
    fail "blocked repo (${blocked_repo}): expected HTTP 403 with 'repository not allowed', got HTTP 403 with body: $(read_err "$blocked_body")"
  else
    fail "blocked repo (${blocked_repo}): expected HTTP 403 with 'repository not allowed', got HTTP ${probe_code} (rc=${probe_rc}) $(read_err "$blocked_err")"
  fi
else
  skip "blocked repo policy check (E2E_BLOCKED_REPO unset)"
fi

total=$((pass_count + fail_count))
echo "Summary: ${pass_count}/${total} passed, ${fail_count} failed, ${skip_count} skipped"
if (( fail_count > 0 )); then
  exit 1
fi
