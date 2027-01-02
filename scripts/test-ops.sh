#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
OPS_SH="${repo_root}/scripts/ops.sh"

# shellcheck source=scripts/test-lib.sh
source "${repo_root}/scripts/test-lib.sh"

make_stub_gitrelay() {
  local path="$1"
  local ver="$2"
  local hc_mode="$3" # pass | fail
  cat > "$path" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  --version)
    echo "gitrelay ${ver} (commit abcdef0, built 2026-01-01T00:00:00Z)"
    exit 0
    ;;
  healthcheck)
    hc_attempt=1
    if [[ -n "\${STUB_HC_LOG:-}" ]]; then
      echo "healthcheck" >> "\$STUB_HC_LOG"
      hc_attempt="\$(wc -l < "\$STUB_HC_LOG" | tr -d ' ')"
    fi
    if [[ -n "\${STUB_HC_PASS_AFTER:-}" ]] && (( hc_attempt >= STUB_HC_PASS_AFTER )); then
      exit 0
    fi
    if [[ "${hc_mode}" == "pass" ]]; then
      exit 0
    fi
    if [[ -n "\${STUB_HC_STDOUT:-}" ]]; then
      printf '%s\n' "\$STUB_HC_STDOUT"
    fi
    if [[ -n "\${STUB_HC_STDERR:-}" ]]; then
      printf '%s\n' "\$STUB_HC_STDERR" >&2
    fi
    exit 1
    ;;
  *)
    exit 1
    ;;
esac
EOF
  chmod 0755 "$path"
}

make_common_stubs() {
  local dir="$1"
  local stubs="${dir}/stubs"
  mkdir -p "$stubs"

  cat > "${stubs}/systemctl" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_SYSTEMCTL_LOG:-}" ]]; then
  echo "$*" >> "$STUB_SYSTEMCTL_LOG"
fi
case "${1:-}" in
  restart|reload)
    if [[ "${STUB_SYSTEMCTL_RESTART_FAIL:-0}" == "1" ]]; then
      exit 1
    fi
    exit 0
    ;;
  is-active)
    if [[ -n "${STUB_SYSTEMCTL_STATE:-}" ]]; then
      if [[ "${2:-}" != "--quiet" ]]; then
        echo "$STUB_SYSTEMCTL_STATE"
      fi
      if [[ "$STUB_SYSTEMCTL_STATE" == "active" ]]; then
        exit 0
      fi
      exit 3
    fi
    if [[ "${STUB_SYSTEMCTL_ACTIVE:-1}" == "1" ]]; then
      if [[ "${2:-}" != "--quiet" ]]; then
        echo "active"
      fi
      exit 0
    fi
    exit 3
    ;;
  show)
    prop=""
    shift
    while (( $# > 0 )); do
      case "$1" in
        -p)
          prop="${2:-}"
          shift 2
          ;;
        -p*)
          prop="${1#-p}"
          shift
          ;;
        --value)
          shift
          ;;
        *)
          shift
          ;;
      esac
    done
    case "$prop" in
      InvocationID)
        if [[ -n "${STUB_SYSTEMCTL_INVOCATION_ID:-}" ]]; then
          echo "$STUB_SYSTEMCTL_INVOCATION_ID"
        fi
        ;;
      ActiveEnterTimestamp)
        if [[ -n "${STUB_SYSTEMCTL_ACTIVE_ENTER_TS:-}" ]]; then
          echo "$STUB_SYSTEMCTL_ACTIVE_ENTER_TS"
        fi
        ;;
    esac
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "${stubs}/systemctl"

  cat > "${stubs}/uname" <<'EOF'
#!/usr/bin/env bash
echo "${STUB_ARCH:-x86_64}"
EOF
  chmod 0755 "${stubs}/uname"

  cat > "${stubs}/curl" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_CURL_LOG:-}" ]]; then
  echo "$*" >> "$STUB_CURL_LOG"
fi
out=""
url=""
while (( $# > 0 )); do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    --connect-timeout|--max-time)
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
file_name="$(basename "$url")"
src="${STUB_RELEASE_DIR}/${file_name}"
if [[ ! -f "$src" ]]; then
  echo "curl stub: not found: $src" >&2
  exit 22
fi
if [[ -n "$out" ]]; then
  cp "$src" "$out"
else
  cat "$src"
fi
EOF
  chmod 0755 "${stubs}/curl"

  cat > "${stubs}/caddy" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  validate)
    if [[ "${STUB_CADDY_VALIDATE_FAIL:-0}" == "1" ]]; then
      echo "caddy validate stub failure" >&2
      exit 1
    fi
    exit 0
    ;;
  adapt)
    if [[ -n "${STUB_CADDY_ADAPT_FILE:-}" ]]; then
      cat "$STUB_CADDY_ADAPT_FILE"
      exit 0
    fi
    cat <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "relay.example.com": "log0"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "log0": {
        "encoder": {
          "format": "filter",
          "wrap": { "format": "json" },
          "fields": {
            "request\u003eheaders\u003eAuthorization": { "filter": "delete" },
            "request\u003eheaders\u003eCookie": { "filter": "delete" },
            "request\u003eheaders\u003eProxy-Authorization": { "filter": "delete" },
            "resp_headers\u003eSet-Cookie": { "filter": "delete" },
            "request\u003euri": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "${stubs}/caddy"

  cat > "${stubs}/journalctl" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_JOURNAL_LOG:-}" ]]; then
  echo "$*" >> "$STUB_JOURNAL_LOG"
fi
if [[ -n "${STUB_JOURNAL_FILE:-}" && -f "$STUB_JOURNAL_FILE" ]]; then
  cat "$STUB_JOURNAL_FILE"
  exit 0
fi
if [[ -n "${STUB_ENV_FILE:-}" ]]; then
  listen="127.0.0.1:8080"
  auth="false"
  push="false"
  pmax="134217728"
  rel="false"
  arc="false"
  raw="false"
  lfs="false"
  rmeta="false"
  landing="true"
  repo_allow="false"
  repo_block="false"
  allow_canon=""
  block_canon=""
  if [[ -f "$STUB_ENV_FILE" ]]; then
    listen_raw="$(LC_ALL=C awk -F= 'NR==1{sub(/^\357\273\277/,"")} /^[[:space:]]*LISTEN_ADDR[[:space:]]*=/{sub(/^[^=]*=/,""); sub(/\r$/,""); gsub(/^[[:space:]]*["'\'']?|["'\'']?[[:space:]]*$/,""); v=$0} END{print v}' "$STUB_ENV_FILE")"
    [[ -n "$listen_raw" ]] && listen="$listen_raw"
    grep -Eq '^[[:space:]]*ENABLE_AUTH_PASSTHROUGH[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && auth="true"
    grep -Eq '^[[:space:]]*ENABLE_PUSH[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && push="true"
    pmax_raw="$(LC_ALL=C awk -F= 'NR==1{sub(/^\357\273\277/,"")} /^[[:space:]]*GIT_PUSH_MAX_BYTES[[:space:]]*=/{sub(/^[^=]*=/,""); sub(/\r$/,""); gsub(/^[[:space:]]*["'\'']?|["'\'']?[[:space:]]*$/,""); v=$0} END{print v}' "$STUB_ENV_FILE")"
    if [[ "$pmax_raw" =~ ^[1-9][0-9]*$ ]]; then
      pmax="$pmax_raw"
    fi
    grep -Eq '^[[:space:]]*ENABLE_RELEASE_DOWNLOAD[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && rel="true"
    grep -Eq '^[[:space:]]*ENABLE_ARCHIVE_DOWNLOAD[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && arc="true"
    grep -Eq '^[[:space:]]*ENABLE_RAW_DOWNLOAD[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && raw="true"
    grep -Eq '^[[:space:]]*ENABLE_LFS[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && lfs="true"
    grep -Eq '^[[:space:]]*ENABLE_RELEASE_METADATA[[:space:]]*=[[:space:]]*["'\'']?(true|1)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && rmeta="true"
    grep -Eq '^[[:space:]]*ENABLE_LANDING_PAGE[[:space:]]*=[[:space:]]*["'\'']?(false|0)["'\'']?[[:space:]]*$' "$STUB_ENV_FILE" && landing="false"
    allow_raw="$(LC_ALL=C awk -F= 'NR==1{sub(/^\357\273\277/,"")} /^[[:space:]]*ALLOWED_REPOS[[:space:]]*=/{sub(/^[^=]*=/,""); sub(/\r$/,""); gsub(/^[[:space:]]*["'\'']?|["'\'']?[[:space:]]*$/,""); v=$0} END{print v}' "$STUB_ENV_FILE")"
    block_raw="$(LC_ALL=C awk -F= 'NR==1{sub(/^\357\273\277/,"")} /^[[:space:]]*BLOCKED_REPOS[[:space:]]*=/{sub(/^[^=]*=/,""); sub(/\r$/,""); gsub(/^[[:space:]]*["'\'']?|["'\'']?[[:space:]]*$/,""); v=$0} END{print v}' "$STUB_ENV_FILE")"
    canon_rules() {
      LC_ALL=C RAW_RULES="$1" awk '
        BEGIN {
          n = split(ENVIRON["RAW_RULES"], parts, ",")
          cnt = 0
          for (i = 1; i <= n; i++) {
            s = parts[i]
            sub(/^[ \t\r\n]+/, "", s)
            sub(/[ \t\r\n]+$/, "", s)
            if (s == "") continue
            s = tolower(s)
            if (length(s) >= 4 && substr(s, length(s) - 3) == ".git") {
              s = substr(s, 1, length(s) - 4)
            }
            if (!(s in seen)) {
              seen[s] = 1
              cnt++
              rules[cnt] = s
            }
          }
          for (i = 2; i <= cnt; i++) {
            k = rules[i]
            j = i - 1
            while (j >= 1 && rules[j] > k) {
              rules[j + 1] = rules[j]
              j--
            }
            rules[j + 1] = k
          }
          out = ""
          for (i = 1; i <= cnt; i++) {
            out = (out == "" ? rules[i] : out "," rules[i])
          }
          printf "%s", out
        }
      '
    }
    allow_canon="$(canon_rules "$allow_raw")"
    block_canon="$(canon_rules "$block_raw")"
    [[ -n "$allow_canon" ]] && repo_allow="true"
    [[ -n "$block_canon" ]] && repo_block="true"
  fi
  allow_sha="$(printf '%s' "$allow_canon" | sha256sum | awk '{print tolower($1)}')"
  block_sha="$(printf '%s' "$block_canon" | sha256sum | awk '{print tolower($1)}')"
  printf '{"level":"INFO","msg":"service started","listen":"%s","version":"v0.2.0","auth_passthrough":%s,"push_enabled":%s,"git_push_max_bytes":%s,"release_download_enabled":%s,"archive_download_enabled":%s,"raw_download_enabled":%s,"lfs_enabled":%s,"release_metadata_enabled":%s,"landing_page_enabled":%s,"repo_allowlist_enabled":%s,"repo_blocklist_enabled":%s,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$listen" "$auth" "$push" "$pmax" "$rel" "$arc" "$raw" "$lfs" "$rmeta" "$landing" "$repo_allow" "$repo_block" "$allow_sha" "$block_sha"
fi
EOF
  chmod 0755 "${stubs}/journalctl"
}

make_stub_flock() {
  local path="$1"
  cat > "$path" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_FLOCK_LOG:-}" ]]; then
  echo "$*" >> "$STUB_FLOCK_LOG"
fi
if [[ "${STUB_FLOCK_FAIL:-0}" == "1" ]]; then
  exit 1
fi
exit 0
EOF
  chmod 0755 "$path"
}

make_stub_systemctl_nocaddy() {
  local path="$1"
  cat > "$path" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "is-active" ]]; then
  if [[ "${2:-}" == "gitrelay" ]]; then
    echo "active"
    exit 0
  fi
  echo "inactive"
  exit 3
fi
exit 0
EOF
  chmod 0755 "$path"
}

make_stub_curl_metrics() {
  local path="$1"
  local requests="$2"
  local active="$3"
  local upstream_errors="$4"
  local uptime_s="$5"
  cat > "$path" <<EOF
#!/usr/bin/env bash
set -euo pipefail
if [[ -n "\${STUB_CURL_ARGS_LOG:-}" ]]; then
  printf '%s\n' "\$*" >> "\$STUB_CURL_ARGS_LOG"
fi
noproxy_val=""
while (( \$# > 0 )); do
  case "\$1" in
    --noproxy)
      (( \$# >= 2 )) || exit 1
      noproxy_val="\$2"
      shift 2
      ;;
    --max-time)
      (( \$# >= 2 )) || exit 1
      shift 2
      ;;
    *)
      shift
      ;;
  esac
done
if [[ "\$noproxy_val" != "*" ]]; then
  echo "expected --noproxy '*' on loopback metrics curl probe" >&2
  exit 1
fi
cat <<'METRICS'
gitrelay_requests_total ${requests}
gitrelay_active_requests ${active}
gitrelay_upstream_errors_total ${upstream_errors}
gitrelay_uptime_seconds ${uptime_s}
METRICS
EOF
  chmod 0755 "$path"
}

make_stub_ss_fail() {
  local path="$1"
  cat > "$path" <<'EOF'
#!/usr/bin/env bash
echo "ss stub should not be called" >&2
exit 1
EOF
  chmod 0755 "$path"
}

make_stub_ss_listen() {
  local path="$1"
  local line="$2"
  local quoted_line
  printf -v quoted_line '%q' "$line"
  cat > "$path" <<EOF
#!/usr/bin/env bash
printf '%s\n' ${quoted_line}
EOF
  chmod 0755 "$path"
}

setup_stub_env() {
  local dir="$1"
  local ver="$2"
  local hc_mode="$3"
  make_common_stubs "$dir"
  mkdir -p "${dir}/bin"
  make_stub_gitrelay "${dir}/bin/gitrelay" "$ver" "$hc_mode"
}

prepare_release_dir() {
  local rel_dir="$1"
  local arch="$2"
  local ver="$3"
  local hc_mode="$4"
  local corrupt_sum="${5:-0}"
  mkdir -p "$rel_dir"
  local bin_name="gitrelay-linux-${arch}"
  make_stub_gitrelay "${rel_dir}/${bin_name}" "$ver" "$hc_mode"
  local sum
  sum="$(sha256sum "${rel_dir}/${bin_name}" | awk '{print $1}')"
  if [[ "$corrupt_sum" == "1" ]]; then
    sum="0000000000000000000000000000000000000000000000000000000000000000"
  fi
  printf '%s  %s\n' "$sum" "$bin_name" > "${rel_dir}/SHA256SUMS"
  printf 'ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff  gitrelay-linux-other\n' >> "${rel_dir}/SHA256SUMS"
}

run_ops() {
  local dir="$1"
  shift
  CURL_BIN="${CURL_BIN:-${dir}/stubs/curl}" \
  UNAME_BIN="${UNAME_BIN:-${dir}/stubs/uname}" \
  SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-${dir}/stubs/systemctl}" \
  CADDY_BIN="${CADDY_BIN:-${dir}/stubs/caddy}" \
  JOURNALCTL_BIN="${JOURNALCTL_BIN:-${dir}/stubs/journalctl}" \
  HEALTHCHECK_ATTEMPTS="${HEALTHCHECK_ATTEMPTS:-2}" \
  HEALTHCHECK_INTERVAL="${HEALTHCHECK_INTERVAL:-0}" \
  "$OPS_SH" "$@"
}

test_help_output() {
  local out
  out="$("$OPS_SH" --help 2>&1)"
  grep -q 'ops.sh status .*--skip-caddy-check' <<< "$out"
  grep -q 'ops.sh upgrade ' <<< "$out"
  grep -q 'ops.sh rollback ' <<< "$out"
  grep -q 'ops.sh feature list .*--skip-caddy-check' <<< "$out"
  grep -q 'ops.sh feature enable .*--site' <<< "$out"
  grep -q 'ops.sh feature disable .*--skip-caddy-check' <<< "$out"
  grep -q 'ops.sh policy list ' <<< "$out"
  grep -q 'ops.sh policy allow-add ' <<< "$out"
  grep -q 'ops.sh policy allow-remove ' <<< "$out"
  grep -q 'ops.sh policy allow-clear ' <<< "$out"
  grep -q 'ops.sh policy block-add ' <<< "$out"
  grep -q 'ops.sh policy block-remove ' <<< "$out"
  grep -q 'ops.sh policy block-clear ' <<< "$out"
  grep -q -- '--base-url' <<< "$out"
  grep -q -- '--no-rollback' <<< "$out"
  grep -q -- '--with-ops' <<< "$out"
  grep -q -- '--ops-path' <<< "$out"
  grep -q -- '--templates-dir' <<< "$out"
  grep -q -- '--push-max-bytes' <<< "$out"
  grep -q -- '--with-auth-passthrough' <<< "$out"
  grep -q -- '--skip-caddy-check' <<< "$out"
  grep -q 'OPS_SCRIPT_PATH' <<< "$out"
  grep -q 'TAR_BIN' <<< "$out"
  grep -q 'SKIP_CADDY_CHECK' <<< "$out"
  grep -q 'SHA256SUM_BIN' <<< "$out"
  grep -q 'ENABLE_RAW_DOWNLOAD' <<< "$out"
  grep -q 'raw-download' <<< "$out"
  grep -q 'ENABLE_LFS' <<< "$out"
  grep -q 'ENABLE_RELEASE_METADATA' <<< "$out"
  grep -q 'release-metadata' <<< "$out"
  grep -q 'ENABLE_LANDING_PAGE' <<< "$out"
  grep -q 'landing-page' <<< "$out"
  grep -q "latest" <<< "$out"
  grep -q 'CURL_CONNECT_TIMEOUT' <<< "$out"
  grep -q 'CURL_MAX_TIME' <<< "$out"
}

test_upgrade_success_amd64() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  echo "LISTEN_ADDR=127.0.0.1:18080" > "$envf"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"

  local out
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    HEALTHCHECK_ATTEMPTS=3 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --base-url "https://relay.example.com/releases/v0.2.0" v0.2.0
  )"
  grep -q 'upgraded:' <<< "$out"
  grep -q 'v0.2.0' <<< "$out"
  "$bin" --version | grep -q 'v0.2.0'
  "${bin}.bak" --version | grep -q 'v0.1.0'
  grep -q '^restart gitrelay$' "${dir}/systemctl.log"
}

test_upgrade_success_arm64() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "arm64" "nightly" "pass"

  STUB_ARCH=aarch64 \
  STUB_RELEASE_DIR="${dir}/release" \
  run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" nightly >/dev/null

  "$bin" --version | grep -q 'nightly'
}

test_upgrade_unsupported_arch() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"

  if STUB_ARCH=riscv64 \
     run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  "$bin" --version | grep -q 'v0.1.0'
}

test_upgrade_checksum_mismatch() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass" 1

  if STUB_ARCH=x86_64 \
     STUB_RELEASE_DIR="${dir}/release" \
     run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  "$bin" --version | grep -q 'v0.1.0'
  [[ ! -e "${bin}.bak" ]]
}

test_upgrade_auto_rollback_on_healthcheck_fail() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"

  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0 2>&1
  )"; then
    return 1
  fi
  grep -q 'rolling back' <<< "$err_out"
  "$bin" --version | grep -q 'v0.1.0'
  local restarts
  restarts="$(grep -c '^restart gitrelay$' "${dir}/systemctl.log")"
  [[ "$restarts" == "2" ]]
}

test_upgrade_no_rollback_flag() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"

  if STUB_ARCH=x86_64 \
     STUB_RELEASE_DIR="${dir}/release" \
     run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  "$bin" --version | grep -q 'v0.2.0'
}

test_rollback_recovery_and_missing_backup() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "fail"
  local bin="${dir}/bin/gitrelay"

  # Missing backup should fail
  if run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env" >/dev/null 2>&1; then
    return 1
  fi

  make_stub_gitrelay "${bin}.bak" "v0.1.0" "pass"
  local out
  out="$(run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env")"
  grep -q 'rolled back:' <<< "$out"
  grep -q 'v0.1.0' <<< "$out"
  "$bin" --version | grep -q 'v0.1.0'
}

test_feature_list_defaults_and_values() {
  local dir="$1"
  local out
  out="$("$OPS_SH" feature list --env-file "${dir}/nonexistent.env")"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=false (default)$' <<< "$out"
  grep -q '^ENABLE_PUSH=false (default)$' <<< "$out"
  grep -q '^GIT_PUSH_MAX_BYTES=134217728 (default)$' <<< "$out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=false (default)$' <<< "$out"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=false (default)$' <<< "$out"
  grep -q '^ENABLE_RAW_DOWNLOAD=false (default)$' <<< "$out"
  grep -q '^ENABLE_LFS=false (default)$' <<< "$out"
  grep -q '^ENABLE_RELEASE_METADATA=false (default)$' <<< "$out"
  grep -q '^ENABLE_LANDING_PAGE=true (default)$' <<< "$out"

  local envf="${dir}/gitrelay.env"
  cat > "$envf" <<'EOF'
ENABLE_AUTH_PASSTHROUGH=true
GIT_PUSH_MAX_BYTES=67108864
ENABLE_RELEASE_DOWNLOAD=1
ENABLE_RAW_DOWNLOAD=true
ENABLE_LFS=true
ENABLE_LANDING_PAGE=false
EOF
  out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' <<< "$out"
  grep -q '^ENABLE_PUSH=false (default)$' <<< "$out"
  grep -q '^GIT_PUSH_MAX_BYTES=67108864$' <<< "$out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' <<< "$out"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=false (default)$' <<< "$out"
  grep -q '^ENABLE_RAW_DOWNLOAD=true$' <<< "$out"
  grep -q '^ENABLE_LFS=true$' <<< "$out"
  grep -q '^ENABLE_RELEASE_METADATA=false (default)$' <<< "$out"
  grep -q '^ENABLE_LANDING_PAGE=false$' <<< "$out"
}

test_feature_enable_disable_preserves_env_and_perms() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"

  local envf="${dir}/nested/etc/gitrelay.env"
  # Parent dir does not exist yet
  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download >/dev/null

  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' "$envf"

  # Add comments, unrelated keys, custom perms
  cat > "$envf" <<'EOF'
# Custom operator comment
LISTEN_ADDR=127.0.0.1:18080
MAX_CONCURRENT=12
ENABLE_RELEASE_DOWNLOAD=true
EOF
  chmod 0640 "$envf"

  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" archive-download >/dev/null

  grep -q '^# Custom operator comment$' "$envf"
  grep -q '^LISTEN_ADDR=127.0.0.1:18080$' "$envf"
  grep -q '^MAX_CONCURRENT=12$' "$envf"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' "$envf"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=true$' "$envf"

  local mode
  mode="$(stat -c '%a' "$envf")"
  [[ "$mode" == "640" ]]

  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" release-download >/dev/null

  grep -q '^ENABLE_RELEASE_DOWNLOAD=false$' "$envf"
  grep -q '^MAX_CONCURRENT=12$' "$envf"
}

test_feature_push_auth_dependency_and_max_bytes() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  cp "${repo_root}/deploy/gitrelay.caddy" "$caddyfile"
  echo "LISTEN_ADDR=127.0.0.1:8080" > "$envf"

  # Enabling push without auth-passthrough must fail
  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" push >/dev/null 2>&1; then
    return 1
  fi
  if grep -q '^ENABLE_PUSH=true$' "$envf"; then
    return 1
  fi

  # Invalid push-max-bytes values must fail
  local bad
  for bad in 0 -1 1073741825 abc; do
    if STUB_ENV_FILE="$envf" \
       run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" --with-auth-passthrough --push-max-bytes "$bad" push >/dev/null 2>&1; then
      return 1
    fi
  done

  # Enabling push with --with-auth-passthrough and valid lower bound (1) succeeds
  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" --with-auth-passthrough --push-max-bytes 1 push >/dev/null

  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"
  grep -q '^ENABLE_PUSH=true$' "$envf"
  grep -q '^GIT_PUSH_MAX_BYTES=1$' "$envf"

  # Upper bound (1073741824) succeeds
  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" --push-max-bytes 1073741824 push >/dev/null
  grep -q '^GIT_PUSH_MAX_BYTES=1073741824$' "$envf"

  # Disabling auth-passthrough while push is enabled must fail
  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" auth-passthrough >/dev/null 2>&1; then
    return 1
  fi
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # Disabling push first, then auth-passthrough succeeds
  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" push >/dev/null

  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" auth-passthrough >/dev/null

  grep -q '^ENABLE_PUSH=false$' "$envf"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=false$' "$envf"
}

test_feature_caddy_log_redaction_checks() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  local multi_caddyfile="${dir}/Caddyfile.multi"
  local adapt_json="${dir}/adapt.json"
  cp "${repo_root}/deploy/gitrelay.caddy" "$caddyfile"

  cat > "$multi_caddyfile" <<'CADDY'
other.example.com {
	@allowed remote_ip 198.51.100.10
	handle @allowed {
		reverse_proxy 127.0.0.1:9000
	}
}
relay.example.com {
	@allowed remote_ip 203.0.113.10
	handle @allowed {
		reverse_proxy 127.0.0.1:8080
	}
}
CADDY

  # 1. log_credentials: true on the target site's server must block
  cat > "$adapt_json" <<'JSON'
{
  "apps": { "http": { "servers": { "srv0": { "logs": { "log_credentials": true, "logger_names": { "relay.example.com": "log0" } } } } } },
  "logging": { "logs": { "log0": { "encoder": {
    "format": "filter",
    "fields": {
      "request>headers>Authorization": { "filter": "delete" },
      "request>headers>Cookie": { "filter": "delete" },
      "request>headers>Proxy-Authorization": { "filter": "delete" },
      "resp_headers>Set-Cookie": { "filter": "delete" }
    }
  } } } }
}
JSON
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null 2>&1; then
    return 1
  fi

  # 2. Missing Set-Cookie filter on the target site logger must block
  cat > "$adapt_json" <<'JSON'
{
  "apps": { "http": { "servers": { "srv0": { "logs": { "logger_names": { "relay.example.com": "log0" } } } } } },
  "logging": { "logs": { "log0": { "encoder": {
    "format": "filter",
    "fields": {
      "request\u003eheaders\u003eAuthorization": { "filter": "delete" },
      "request\u003eheaders\u003eCookie": { "filter": "delete" },
      "request\u003eheaders\u003eProxy-Authorization": { "filter": "delete" }
    }
  } } } }
}
JSON
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null 2>&1; then
    return 1
  fi

  # 3. Multi-site false-pass rejection: only other.example.com redacts logs, relay.example.com does not
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "other.example.com": "other_log",
              "relay.example.com": "relay_log"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "other_log": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      },
      "relay_log": {
        "encoder": {
          "format": "json"
        }
      }
    }
  }
}
JSON
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$multi_caddyfile" --site relay.example.com auth-passthrough >/dev/null 2>&1; then
    return 1
  fi

  # 4. Multi-site Caddyfile without --site or RELAY_SITE must fail closed
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "other.example.com": "other_site",
              "relay.example.com": "gitrelay_site"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "other_site": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "replace", "value": "REDACTED" },
            "request>headers>Cookie": { "filter": "replace", "value": "REDACTED" },
            "request>headers>Proxy-Authorization": { "filter": "replace", "value": "REDACTED" },
            "resp_headers>Set-Cookie": { "filter": "replace", "value": "REDACTED" }
          }
        }
      },
      "gitrelay_site": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
  local err_out=""
  if err_out="$(
    STUB_ENV_FILE="$envf" \
    STUB_CADDY_ADAPT_FILE="$adapt_json" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$multi_caddyfile" auth-passthrough 2>&1
  )"; then
    return 1
  fi
  grep -q 'pass --site DOMAIN' <<< "$err_out"

  # 5. Multi-site --site disambiguation: relay.example.com deletes all four headers while other.example.com uses replace -> passes
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_ADAPT_FILE="$adapt_json" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$multi_caddyfile" --site relay.example.com auth-passthrough >/dev/null
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # RELAY_SITE env override also disambiguates
  rm -f "$envf"
  RELAY_SITE="relay.example.com" \
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_ADAPT_FILE="$adapt_json" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$multi_caddyfile" auth-passthrough >/dev/null
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # 6. Array-valued logger_names (Caddy 2.8+): fails if any mapped logger omits delete, passes when all delete
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "relay.example.com": ["log0", "log1"]
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "log0": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      },
      "log1": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "replace", "value": "REDACTED" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
  rm -f "$envf"
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null 2>&1; then
    return 1
  fi

  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "relay.example.com": ["log0", "log1"]
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "log0": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      },
      "log1": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request\u003eheaders\u003eAuthorization": { "filter": "delete" },
            "request\u003eheaders\u003eCookie": { "filter": "delete" },
            "request\u003eheaders\u003eProxy-Authorization": { "filter": "delete" },
            "resp_headers\u003eSet-Cookie": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_ADAPT_FILE="$adapt_json" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # 7. default_logger_name fallback: applies only when target host has no explicit logger_names entry
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "default_logger_name": "default_redacted",
            "logger_names": {
              "other.example.com": "other_log"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "default_redacted": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      },
      "other_log": {
        "encoder": { "format": "json" }
      }
    }
  }
}
JSON
  rm -f "$envf"
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_ADAPT_FILE="$adapt_json" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # Explicit unredacted logger_names entry must NOT fall back to redacted default_logger_name
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "default_logger_name": "default_redacted",
            "logger_names": {
              "relay.example.com": "unredacted_log"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "default_redacted": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      },
      "unredacted_log": {
        "encoder": { "format": "json" }
      }
    }
  }
}
JSON
  rm -f "$envf"
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" auth-passthrough >/dev/null 2>&1; then
    return 1
  fi

  # 8. feature enable lfs requires request>uri delete on target site logger, unless --skip-caddy-check is passed
  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "relay.example.com": "log0"
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "log0": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request>headers>Authorization": { "filter": "delete" },
            "request>headers>Cookie": { "filter": "delete" },
            "request>headers>Proxy-Authorization": { "filter": "delete" },
            "resp_headers>Set-Cookie": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
  rm -f "$envf"
  if STUB_ENV_FILE="$envf" \
     STUB_CADDY_ADAPT_FILE="$adapt_json" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" lfs >/dev/null 2>&1; then
    return 1
  fi

  cat > "$adapt_json" <<'JSON'
{
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "logs": {
            "logger_names": {
              "relay.example.com": ["log0"]
            }
          }
        }
      }
    }
  },
  "logging": {
    "logs": {
      "log0": {
        "encoder": {
          "format": "filter",
          "fields": {
            "request\u003euri": { "filter": "delete" }
          }
        }
      }
    }
  }
}
JSON
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_ADAPT_FILE="$adapt_json" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" lfs >/dev/null
  grep -q '^ENABLE_LFS=true$' "$envf"

  # 9. --skip-caddy-check bypasses Caddy validation for both auth-passthrough and lfs
  rm -f "$envf"
  STUB_ENV_FILE="$envf" \
  STUB_CADDY_VALIDATE_FAIL=1 \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" --skip-caddy-check auth-passthrough >/dev/null
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  STUB_ENV_FILE="$envf" \
  STUB_CADDY_VALIDATE_FAIL=1 \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" --skip-caddy-check lfs >/dev/null
  grep -q '^ENABLE_LFS=true$' "$envf"
}

test_feature_empty_push_max_bytes_no_field_shift() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"

  cat > "$envf" <<'EOF'
ENABLE_AUTH_PASSTHROUGH=true
GIT_PUSH_MAX_BYTES=
ENABLE_RELEASE_DOWNLOAD=true
ENABLE_ARCHIVE_DOWNLOAD=false
EOF

  local out
  out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' <<< "$out"
  grep -q '^ENABLE_PUSH=false (default)$' <<< "$out"
  grep -q '^GIT_PUSH_MAX_BYTES=$' <<< "$out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' <<< "$out"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=false$' <<< "$out"

  # Enabling archive-download should still preserve expected release_download=true for startup log verification
  STUB_ENV_FILE="$envf" \
  STUB_JOURNAL_LOG="${dir}/journal.args" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" archive-download >/dev/null

  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=true$' "$envf"
  grep -q -- '--since ' "${dir}/journal.args"
}

test_feature_rollback_env_file_on_failure() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "fail"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"

  # Case 1: Existing ENV_FILE is restored with original content and permissions on healthcheck failure
  cat > "$envf" <<'EOF'
# Original config
LISTEN_ADDR=127.0.0.1:8080
ENABLE_RELEASE_DOWNLOAD=false
EOF
  chmod 0640 "$envf"

  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download >/dev/null 2>&1; then
    return 1
  fi

  grep -q '^# Original config$' "$envf"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=false$' "$envf"
  if grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' "$envf"; then
    return 1
  fi
  local mode
  mode="$(stat -c '%a' "$envf")"
  [[ "$mode" == "640" ]]
  [[ -z "$(find "$(dirname "$envf")" -maxdepth 1 \( -name 'gitrelay.env.tmp.*' -o -name 'gitrelay.env.bak.*' \))" ]]

  # Case 2: Newly created ENV_FILE is removed on restart failure
  local new_env="${dir}/fresh/gitrelay.env"
  if STUB_SYSTEMCTL_RESTART_FAIL=1 \
     run_ops "$dir" feature enable --env-file "$new_env" --bin "$bin" release-download >/dev/null 2>&1; then
    return 1
  fi
  [[ ! -e "$new_env" ]]
  [[ -z "$(find "$(dirname "$new_env")" -maxdepth 1 \( -name 'gitrelay.env.tmp.*' -o -name 'gitrelay.env.bak.*' \))" ]]
}

assert_feature_startup_log_mismatch_rollback() {
  local dir="$1"
  local feature="$2"
  local env_key="$3"
  local log_key="$4"
  local use_caddyfile="$5"

  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local jfile="${dir}/journal.log"
  local sc_log="${dir}/systemctl.log"
  local caddy_args=()
  if [[ "$use_caddyfile" == "1" ]]; then
    local caddyfile="${dir}/Caddyfile"
    cp "${repo_root}/deploy/gitrelay.caddy" "$caddyfile"
    caddy_args=(--caddyfile "$caddyfile")
  fi
  echo '{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false}' > "$jfile"

  # Case 1: Newly created ENV_FILE is removed and gitrelay is restarted twice (initial + rollback)
  local err_out=""
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature" 2>&1
  )"; then
    return 1
  fi
  grep -q "${log_key}(expected=true)" <<< "$err_out"
  grep -q "warn: rolled back ${envf} and gitrelay is healthy" <<< "$err_out"
  [[ ! -e "$envf" ]]
  [[ "$(grep -c '^restart gitrelay$' "$sc_log")" == "2" ]]

  # Retrying after rollback must not falsely exit 0 as unchanged
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature" 2>&1
  )"; then
    return 1
  fi
  if grep -q '^unchanged:' <<< "$err_out"; then
    return 1
  fi
  [[ ! -e "$envf" ]]

  # Case 2: Pre-existing ENV_FILE is restored with original content and permissions
  cat > "$envf" <<EOF
# Original ${feature} config
LISTEN_ADDR=127.0.0.1:8080
${env_key}=false
EOF
  chmod 0640 "$envf"
  : > "$sc_log"

  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature" 2>&1
  )"; then
    return 1
  fi
  grep -q "${log_key}(expected=true)" <<< "$err_out"
  grep -q "warn: rolled back ${envf} and gitrelay is healthy" <<< "$err_out"
  grep -q "^# Original ${feature} config$" "$envf"
  grep -q "^${env_key}=false$" "$envf"
  if grep -q "^${env_key}=true$" "$envf"; then
    return 1
  fi
  local mode
  mode="$(stat -c '%a' "$envf")"
  [[ "$mode" == "640" ]]
  [[ "$(grep -c '^restart gitrelay$' "$sc_log")" == "2" ]]

  local list_out=""
  list_out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q "^${env_key}=false$" <<< "$list_out"

  # Retrying on mismatch must fail again rather than returning 0 as unchanged
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature" 2>&1
  )"; then
    return 1
  fi
  if grep -q '^unchanged:' <<< "$err_out"; then
    return 1
  fi
  grep -q "^${env_key}=false$" "$envf"

  # Retrying with a matching startup log succeeds cleanly (not unchanged)
  local retry_out=""
  retry_out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature"
  )"
  grep -q "^enabled: ${feature} " <<< "$retry_out"
  if grep -q '^unchanged:' <<< "$retry_out"; then
    return 1
  fi
  grep -q "^${env_key}=true$" "$envf"
}

assert_feature_enable_disable_and_rollback() {
  local dir="$1"
  local feature="$2"
  local env_key="$3"
  local log_key="$4"
  local requires_caddyfile="$5"

  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddy_args=()
  local out=""

  if [[ "$requires_caddyfile" == "1" ]]; then
    local caddyfile="${dir}/Caddyfile"
    cp "${repo_root}/deploy/gitrelay.caddy" "$caddyfile"
    caddy_args=(--caddyfile "$caddyfile")

    # Enabling must fail without a readable Caddyfile unless --skip-caddy-check is passed
    if STUB_ENV_FILE="$envf" \
       run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" "$feature" >/dev/null 2>&1; then
      return 1
    fi

    out="$(
      STUB_ENV_FILE="$envf" \
      run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature"
    )"
  else
    # Enabling must work independently of auth-passthrough and without a Caddyfile
    out="$(
      STUB_ENV_FILE="$envf" \
      run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" "$feature"
    )"
  fi
  grep -Eq "^\[OK\] startup log verified: (.* )?${log_key}=true( |$)" <<< "$out"
  grep -q "^enabled: ${feature} " <<< "$out"
  grep -q "^${env_key}=true$" "$envf"

  out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=false (default)$' <<< "$out"
  grep -q "^${env_key}=true$" <<< "$out"

  # Flags restricted to push must be rejected, while --skip-caddy-check skips Caddy validation
  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" --with-auth-passthrough "$feature" >/dev/null 2>&1; then
    return 1
  fi
  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" --push-max-bytes 1024 "$feature" >/dev/null 2>&1; then
    return 1
  fi
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" --skip-caddy-check "$feature"
  )"
  grep -q "^unchanged: ${feature} already enabled " <<< "$out"

  # Disabling with --skip-caddy-check updates the env file and verifies startup log
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" --skip-caddy-check "$feature"
  )"
  grep -Eq "^\[OK\] startup log verified: (.* )?${log_key}=false( |$)" <<< "$out"
  grep -q "^disabled: ${feature} " <<< "$out"
  grep -q "^${env_key}=false$" "$envf"

  # Rollback restores previous false state when restart/healthcheck fails
  make_stub_gitrelay "$bin" "v0.2.0" "fail"
  if STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" "${caddy_args[@]}" "$feature" >/dev/null 2>&1; then
    return 1
  fi
  grep -q "^${env_key}=false$" "$envf"
}

assert_status_feature_and_metrics() {
  local dir="$1"
  local env_key="$2"
  local feature_key="$3"
  local metrics_payload="$4"
  local expected_features_line="$5"
  local expected_metrics_line="$6"

  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"

  cat > "$envf" <<EOF
LISTEN_ADDR=127.0.0.1:8080
${env_key}=true
EOF

  mkdir -p "${dir}/metrics_dir"
  printf '%s\n' "$metrics_payload" > "${dir}/metrics_dir/metrics"

  local ss_stub="${dir}/stubs/ss"
  make_stub_ss_listen "$ss_stub" 'LISTEN 0 4096 *:443 *:* users:(("caddy",pid=1234,fd=7))'

  local out
  out="$(
    STUB_RELEASE_DIR="${dir}/metrics_dir" \
    STUB_ENV_FILE="$envf" \
    SS_BIN="$ss_stub" \
    run_ops "$dir" status --caddyfile "$caddyfile" --env-file "$envf" --bin "$bin"
  )"
  grep -Fqx -- "$expected_features_line" <<< "$out"
  grep -Fqx -- "$expected_metrics_line" <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # Invalid boolean surfaces as [WARN] in status
  cat > "$envf" <<EOF
LISTEN_ADDR=127.0.0.1:8080
${env_key}=notabool
EOF
  out="$(
    STUB_RELEASE_DIR="${dir}/metrics_dir" \
    STUB_ENV_FILE="$envf" \
    SS_BIN="$ss_stub" \
    run_ops "$dir" status --caddyfile "$caddyfile" --env-file "$envf" --bin "$bin"
  )"
  grep -Eq "^\[WARN\] features: (.* )?${feature_key}=invalid( .*)? \(invalid boolean for ${env_key}\)$" <<< "$out"
}

test_feature_startup_log_mismatch_detected() {
  assert_feature_startup_log_mismatch_rollback "$1" "release-download" "ENABLE_RELEASE_DOWNLOAD" "release_download_enabled" 0
}

test_feature_lfs_enable_disable_and_rollback() {
  assert_feature_enable_disable_and_rollback "$1" "lfs" "ENABLE_LFS" "lfs_enabled" 1
}

test_feature_lfs_startup_log_mismatch_detected() {
  assert_feature_startup_log_mismatch_rollback "$1" "lfs" "ENABLE_LFS" "lfs_enabled" 1
}

test_status_reports_lfs_feature_and_metrics() {
  assert_status_feature_and_metrics "$1" "ENABLE_LFS" "lfs" \
'# TYPE gitrelay_requests_total counter
gitrelay_requests_total 42
# TYPE gitrelay_receive_pack_total counter
gitrelay_receive_pack_total 0
# TYPE gitrelay_release_downloads_total counter
gitrelay_release_downloads_total 3
# TYPE gitrelay_archive_downloads_total counter
gitrelay_archive_downloads_total 1
# TYPE gitrelay_lfs_batch_total counter
gitrelay_lfs_batch_total 7
# TYPE gitrelay_lfs_downloads_total counter
gitrelay_lfs_downloads_total 12
# TYPE gitrelay_active_requests gauge
gitrelay_active_requests 0
# TYPE gitrelay_upstream_errors_total counter
gitrelay_upstream_errors_total 0
# TYPE gitrelay_uptime_seconds gauge
gitrelay_uptime_seconds 300' \
    "[OK] features: auth_passthrough=false push=false release_download=false archive_download=false raw_download=false lfs=true release_metadata=false landing_page=true" \
    "[OK] metrics (http://127.0.0.1:8080/metrics): requests=42 active=0 upstream_errors=0 uptime_s=300 receive_pack=0 release_downloads=3 archive_downloads=1 lfs_batch=7 lfs_downloads=12"
}

test_feature_release_metadata_enable_disable_and_rollback() {
  assert_feature_enable_disable_and_rollback "$1" "release-metadata" "ENABLE_RELEASE_METADATA" "release_metadata_enabled" 0
}

test_feature_release_metadata_startup_log_mismatch_detected() {
  assert_feature_startup_log_mismatch_rollback "$1" "release-metadata" "ENABLE_RELEASE_METADATA" "release_metadata_enabled" 0
}

test_status_reports_release_metadata_feature_and_metrics() {
  assert_status_feature_and_metrics "$1" "ENABLE_RELEASE_METADATA" "release_metadata" \
'# TYPE gitrelay_requests_total counter
gitrelay_requests_total 50
# TYPE gitrelay_receive_pack_total counter
gitrelay_receive_pack_total 0
# TYPE gitrelay_release_downloads_total counter
gitrelay_release_downloads_total 3
# TYPE gitrelay_archive_downloads_total counter
gitrelay_archive_downloads_total 1
# TYPE gitrelay_lfs_batch_total counter
gitrelay_lfs_batch_total 0
# TYPE gitrelay_lfs_downloads_total counter
gitrelay_lfs_downloads_total 0
# TYPE gitrelay_release_metadata_requests_total counter
gitrelay_release_metadata_requests_total 9
# TYPE gitrelay_active_requests gauge
gitrelay_active_requests 0
# TYPE gitrelay_upstream_errors_total counter
gitrelay_upstream_errors_total 0
# TYPE gitrelay_uptime_seconds gauge
gitrelay_uptime_seconds 300' \
    "[OK] features: auth_passthrough=false push=false release_download=false archive_download=false raw_download=false lfs=false release_metadata=true landing_page=true" \
    "[OK] metrics (http://127.0.0.1:8080/metrics): requests=50 active=0 upstream_errors=0 uptime_s=300 receive_pack=0 release_downloads=3 archive_downloads=1 lfs_batch=0 lfs_downloads=0 release_metadata=9"
}

test_feature_raw_download_enable_disable_and_rollback() {
  assert_feature_enable_disable_and_rollback "$1" "raw-download" "ENABLE_RAW_DOWNLOAD" "raw_download_enabled" 0
}

test_feature_raw_download_startup_log_mismatch_detected() {
  assert_feature_startup_log_mismatch_rollback "$1" "raw-download" "ENABLE_RAW_DOWNLOAD" "raw_download_enabled" 0
}

test_status_reports_raw_download_feature_and_metrics() {
  assert_status_feature_and_metrics "$1" "ENABLE_RAW_DOWNLOAD" "raw_download" \
'# TYPE gitrelay_requests_total counter
gitrelay_requests_total 64
# TYPE gitrelay_receive_pack_total counter
gitrelay_receive_pack_total 0
# TYPE gitrelay_release_downloads_total counter
gitrelay_release_downloads_total 3
# TYPE gitrelay_archive_downloads_total counter
gitrelay_archive_downloads_total 1
# TYPE gitrelay_raw_downloads_total counter
gitrelay_raw_downloads_total 14
# TYPE gitrelay_lfs_batch_total counter
gitrelay_lfs_batch_total 0
# TYPE gitrelay_lfs_downloads_total counter
gitrelay_lfs_downloads_total 0
# TYPE gitrelay_release_metadata_requests_total counter
gitrelay_release_metadata_requests_total 2
# TYPE gitrelay_active_requests gauge
gitrelay_active_requests 0
# TYPE gitrelay_upstream_errors_total counter
gitrelay_upstream_errors_total 0
# TYPE gitrelay_uptime_seconds gauge
gitrelay_uptime_seconds 300' \
    "[OK] features: auth_passthrough=false push=false release_download=false archive_download=false raw_download=true lfs=false release_metadata=false landing_page=true" \
    "[OK] metrics (http://127.0.0.1:8080/metrics): requests=64 active=0 upstream_errors=0 uptime_s=300 receive_pack=0 release_downloads=3 archive_downloads=1 raw_downloads=14 lfs_batch=0 lfs_downloads=0 release_metadata=2"
}

test_feature_landing_page_default_true_lifecycle_and_rollback() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local sc_log="${dir}/systemctl.log"
  local out=""

  # 1. Default is true: enabling when unset is a no-op (exits 0 with unchanged, no file created, no restart)
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" landing-page
  )"
  grep -q '^unchanged: landing-page already enabled ' <<< "$out"
  [[ ! -e "$envf" ]]
  if [[ -e "$sc_log" ]] && grep -Eq '^(restart|reload) ' "$sc_log"; then
    echo "did not expect restart/reload on unchanged landing-page enable" >&2
    return 1
  fi

  # 2. Disabling when unset transitions true -> false, writes ENABLE_LANDING_PAGE=false, verifies startup log
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" landing-page
  )"
  grep -Eq '^\[OK\] startup log verified: (.* )?landing_page_enabled=false( |$)' <<< "$out"
  grep -q '^disabled: landing-page ' <<< "$out"
  grep -q '^ENABLE_LANDING_PAGE=false$' "$envf"

  # 3. Disabling again is idempotent (unchanged)
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" landing-page
  )"
  grep -q '^unchanged: landing-page already disabled ' <<< "$out"

  # 4. Re-enabling transitions false -> true and verifies startup log
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" landing-page
  )"
  grep -Eq '^\[OK\] startup log verified: (.* )?landing_page_enabled=true( |$)' <<< "$out"
  grep -q '^enabled: landing-page ' <<< "$out"
  grep -q '^ENABLE_LANDING_PAGE=true$' "$envf"

  # 5. Disabling rolls back when startup log still reports landing_page_enabled=true
  local jfile="${dir}/journal_mismatch.log"
  echo '{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true}' > "$jfile"
  local err_out=""
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" landing-page 2>&1
  )"; then
    return 1
  fi
  grep -q 'landing_page_enabled(expected=false)' <<< "$err_out"
  grep -q "warn: rolled back ${envf} and gitrelay is healthy" <<< "$err_out"
  grep -q '^ENABLE_LANDING_PAGE=true$' "$envf"

  # 6. Status reports landing_page=false when disabled and warns on invalid boolean
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"
  mkdir -p "${dir}/metrics_dir"
  cat > "${dir}/metrics_dir/metrics" <<'EOF'
gitrelay_requests_total 10
gitrelay_active_requests 0
gitrelay_upstream_errors_total 0
gitrelay_uptime_seconds 60
EOF
  local ss_stub="${dir}/stubs/ss"
  make_stub_ss_listen "$ss_stub" 'LISTEN 0 4096 *:443 *:* users:(("caddy",pid=1234,fd=7))'

  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_LANDING_PAGE=false
EOF
  out="$(
    STUB_RELEASE_DIR="${dir}/metrics_dir" \
    STUB_ENV_FILE="$envf" \
    SS_BIN="$ss_stub" \
    run_ops "$dir" status --caddyfile "$caddyfile" --env-file "$envf" --bin "$bin"
  )"
  grep -Fqx -- "[OK] features: auth_passthrough=false push=false release_download=false archive_download=false raw_download=false lfs=false release_metadata=false landing_page=false" <<< "$out"

  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_LANDING_PAGE=notabool
EOF
  out="$(
    STUB_RELEASE_DIR="${dir}/metrics_dir" \
    STUB_ENV_FILE="$envf" \
    SS_BIN="$ss_stub" \
    run_ops "$dir" status --caddyfile "$caddyfile" --env-file "$envf" --bin "$bin"
  )"
  grep -Eq '^\[WARN\] features: (.* )?landing_page=invalid( .*)? \(invalid boolean for ENABLE_LANDING_PAGE\)$' <<< "$out"
}

test_feature_startup_log_older_binary_compatibility() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local jfile="${dir}/journal_old.log"

  # Older binary emits only the 6 pre-existing flags (omits raw_download_enabled and landing_page_enabled)
  echo '{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":true,"archive_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false}' > "$jfile"

  # 1. Toggling release-download succeeds when unmodified newer flags stay at defaults
  local out=""
  out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download
  )"
  grep -q '^enabled: release-download ' <<< "$out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' "$envf"

  # 2. Explicitly toggling raw-download on older binary must fail verification and roll back
  local err_out=""
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" raw-download 2>&1
  )"; then
    return 1
  fi
  grep -q 'raw_download_enabled(expected=true)' <<< "$err_out"
  grep -q "warn: rolled back ${envf} and gitrelay is healthy" <<< "$err_out"
  if grep -q '^ENABLE_RAW_DOWNLOAD=true$' "$envf"; then
    return 1
  fi

  # 3. Explicitly toggling landing-page on older binary must fail verification and roll back
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" landing-page 2>&1
  )"; then
    return 1
  fi
  grep -q 'landing_page_enabled(expected=false)' <<< "$err_out"
  grep -q "warn: rolled back ${envf} and gitrelay is healthy" <<< "$err_out"
  if grep -q '^ENABLE_LANDING_PAGE=false$' "$envf"; then
    return 1
  fi

  # 4. Unmodified newer flag at non-default value must NOT be tolerated when absent from startup log
  cat > "$envf" <<'EOF'
ENABLE_RELEASE_DOWNLOAD=false
ENABLE_LANDING_PAGE=false
EOF
  if err_out="$(
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download 2>&1
  )"; then
    return 1
  fi
  grep -q 'landing_page_enabled(expected=false)' <<< "$err_out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=false$' "$envf"
}

test_existing_allow_list_regression() {
  local dir="$1"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"
  local out
  out="$("$OPS_SH" allow-list --caddyfile "$caddyfile")"
  grep -q 'site: relay.example.com' <<< "$out"
  grep -q 'allowlist: 203.0.113.10' <<< "$out"
}

test_allow_modify_honors_flock_bin() {
  local dir="$1"
  make_common_stubs "$dir"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"

  local flock_stub="${dir}/stubs/flock"
  make_stub_flock "$flock_stub"

  local out
  out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_LOG="${dir}/flock.log" \
    run_ops "$dir" allow-add --caddyfile "$caddyfile" 198.51.100.20
  )"
  grep -q '^added: 198.51.100.20 ' <<< "$out"
  grep -q '^-w 30 9$' "${dir}/flock.log"

  local err_out=""
  if err_out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_FAIL=1 \
    run_ops "$dir" allow-remove --caddyfile "$caddyfile" 198.51.100.20 2>&1
  )"; then
    return 1
  fi
  grep -q 'timed out waiting for lock' <<< "$err_out"
  # Caddyfile should still contain 198.51.100.20 after lock timeout
  out="$("$OPS_SH" allow-list --caddyfile "$caddyfile")"
  grep -q '198.51.100.20' <<< "$out"
}

test_feature_env_update_handles_spaced_assignments_and_crlf() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"

  printf '# CRLF comment\r\nLISTEN_ADDR = 127.0.0.1:18080\r\n  ENABLE_RELEASE_DOWNLOAD = false\r\nENABLE_RELEASE_DOWNLOAD = "0"\r\n  ENABLE_ARCHIVE_DOWNLOAD = false\r\n' > "$envf"

  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download >/dev/null

  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' "$envf"
  local rel_count
  rel_count="$(grep -c 'ENABLE_RELEASE_DOWNLOAD' "$envf")"
  [[ "$rel_count" == "1" ]]
  # Untouched lines keep their original formatting and CRLF endings
  grep -Fq $'# CRLF comment\r' "$envf"
  grep -Fq $'LISTEN_ADDR = 127.0.0.1:18080\r' "$envf"
  grep -Fq $'  ENABLE_ARCHIVE_DOWNLOAD = false\r' "$envf"

  local out
  out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' <<< "$out"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=false$' <<< "$out"
}

test_env_parser_spaced_assignments_quotes_escapes_and_bom() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local metrics_file="${dir}/metrics.txt"
  local curl_stub="${dir}/stubs/curl-metrics"

  cat > "$metrics_file" <<'EOF'
gitrelay_requests_total 10
gitrelay_active_requests 0
gitrelay_upstream_errors_total 0
gitrelay_uptime_seconds 60
EOF
  cat > "$curl_stub" <<EOF
#!/usr/bin/env bash
cat "${metrics_file}"
EOF
  chmod 0755 "$curl_stub"

  # Leading UTF-8 BOM on line 1, spaced assignments, space-after-equals quotes, and trailing spaces/tabs
  printf '\xef\xbb\xbfLISTEN_ADDR = "127.0.0.1:18080"\n' > "$envf"
  cat >> "$envf" <<'EOF'
ENABLE_RAW_DOWNLOAD = true
ENABLE_RELEASE_DOWNLOAD= "true"
ENABLE_ARCHIVE_DOWNLOAD = 'true'   
ENABLE_LFS=   false	
ENABLE_LANDING_PAGE = "false"	
ALLOWED_REPOS = "octocat/hello-world, golang/go"
BLOCKED_REPOS = 'octocat/secret'   
EOF

  local feat_out
  feat_out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_RAW_DOWNLOAD=true$' <<< "$feat_out"
  grep -q '^ENABLE_RELEASE_DOWNLOAD=true$' <<< "$feat_out"
  grep -q '^ENABLE_ARCHIVE_DOWNLOAD=true$' <<< "$feat_out"
  grep -q '^ENABLE_LFS=false$' <<< "$feat_out"
  grep -q '^ENABLE_LANDING_PAGE=false$' <<< "$feat_out"
  if grep -q '^warning:' <<< "$feat_out"; then
    echo "unexpected warning in feature list output: ${feat_out}" >&2
    return 1
  fi

  local policy_out
  policy_out="$("$OPS_SH" policy list --env-file "$envf")"
  grep -q '^ALLOWED_REPOS=octocat/hello-world,golang/go$' <<< "$policy_out"
  grep -q '^BLOCKED_REPOS=octocat/secret$' <<< "$policy_out"
  grep -q '^REPO_POLICY_MODE=allowlist-with-blocklist$' <<< "$policy_out"
  if grep -q '^warning:' <<< "$policy_out"; then
    echo "unexpected warning in policy list output: ${policy_out}" >&2
    return 1
  fi

  # status probes the BOM + spaced + quoted LISTEN_ADDR (127.0.0.1:18080)
  local status_out
  status_out="$(CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf" --bin "$bin" --skip-caddy-check)"
  grep -q '^\[OK\] gitrelay healthcheck (127\.0\.0\.1:18080): passed$' <<< "$status_out"
  grep -q '^\[OK\] metrics (http://127\.0\.0\.1:18080/metrics): ' <<< "$status_out"
  grep -q 'raw_download=true' <<< "$status_out"
  grep -q 'release_download=true' <<< "$status_out"
  grep -q 'archive_download=true' <<< "$status_out"
  grep -q 'landing_page=false' <<< "$status_out"
  grep -q '^\[OK\] repo_policy: allow=octocat/hello-world,golang/go block=octocat/secret mode=allowlist-with-blocklist$' <<< "$status_out"
  if grep -q '^\[WARN\] env:' <<< "$status_out"; then
    echo "unexpected env warning in status output: ${status_out}" >&2
    return 1
  fi

  # feature disable replaces spaced assignment in place with zero duplicates
  STUB_ENV_FILE="$envf" \
  run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" raw-download >/dev/null
  grep -q '^ENABLE_RAW_DOWNLOAD=false$' "$envf"
  local raw_count
  raw_count="$(grep -c 'ENABLE_RAW_DOWNLOAD' "$envf")"
  [[ "$raw_count" == "1" ]]

  # Verify double-quoted escape unescaping (\", \\, \$, \n, \r, \t, unknown \x) and single-quoted literals
  local awk_helpers_def esc_res
  awk_helpers_def="$(sed -n '/^readonly AWK_ENV_HELPERS=/,/^'"'"'$/p' "$OPS_SH")"
  esc_res="$(
    local AWK_ENV_HELPERS=""
    eval "$awk_helpers_def"
    # shellcheck disable=SC2016
    LC_ALL=C awk "${AWK_ENV_HELPERS}"'
      BEGIN {
        rc1 = parse_env_kv("K1 = \"a\\\"b\\\\c\\$d\\te\\xf\"", kv1)
        rc2 = parse_env_kv("K2 = '\''my-org/*,$HOME,\\n'\''   ", kv2)
        rc3 = parse_env_kv("K3 = \"line1\\nline2\\r\"", kv3)
        if (rc1 != 1 || kv1["key"] != "K1" || kv1["val"] != "a\"b\\c$d\te\\xf") exit 11
        if (rc2 != 1 || kv2["key"] != "K2" || kv2["val"] != "my-org/*,$HOME,\\n") exit 12
        if (rc3 != 1 || kv3["key"] != "K3" || kv3["val"] != "line1\nline2\r") exit 13
        print "OK"
      }
    '
  )"
  [[ "$esc_res" == "OK" ]]
}

test_env_parser_warns_and_ignores_export_prefix_without_leaking_values() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local metrics_file="${dir}/metrics.txt"
  local curl_stub="${dir}/stubs/curl-metrics"

  cat > "$metrics_file" <<'EOF'
gitrelay_requests_total 10
gitrelay_active_requests 0
gitrelay_upstream_errors_total 0
gitrelay_uptime_seconds 60
EOF
  cat > "$curl_stub" <<EOF
#!/usr/bin/env bash
cat "${metrics_file}"
EOF
  chmod 0755 "$curl_stub"

  cat > "$envf" <<'EOF'
export ALLOWED_REPOS=octocat/secret-repo-do-not-leak
  export   ENABLE_RAW_DOWNLOAD = true
export LISTEN_ADDR=127.0.0.1:19999
EOF

  local policy_out
  policy_out="$("$OPS_SH" policy list --env-file "$envf")"
  grep -q '^ALLOWED_REPOS=(empty)$' <<< "$policy_out"
  grep -q '^REPO_POLICY_MODE=unrestricted$' <<< "$policy_out"
  grep -q "^warning: ${envf}:1: ALLOWED_REPOS: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$policy_out"
  grep -q "^warning: ${envf}:2: ENABLE_RAW_DOWNLOAD: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$policy_out"
  grep -q "^warning: ${envf}:3: LISTEN_ADDR: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$policy_out"
  if grep -q 'secret-repo-do-not-leak' <<< "$policy_out"; then
    echo "raw repo value leaked in policy list output: ${policy_out}" >&2
    return 1
  fi
  if grep -q '19999' <<< "$policy_out"; then
    echo "raw listen addr value leaked in policy list output: ${policy_out}" >&2
    return 1
  fi

  local feat_out
  feat_out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_RAW_DOWNLOAD=false (default)$' <<< "$feat_out"
  grep -q "^warning: ${envf}:2: ENABLE_RAW_DOWNLOAD: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$feat_out"
  if grep -q 'secret-repo-do-not-leak' <<< "$feat_out"; then
    echo "raw repo value leaked in feature list output: ${feat_out}" >&2
    return 1
  fi

  local status_out
  status_out="$(STUB_ENV_FILE="$envf" CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf" --bin "$bin" --skip-caddy-check)"
  # Must probe default 127.0.0.1:8080, not exported 127.0.0.1:19999
  grep -q '^\[OK\] gitrelay healthcheck (127\.0\.0\.1:8080): passed$' <<< "$status_out"
  grep -q '^\[OK\] repo_policy: allow=(empty) block=(empty) mode=unrestricted$' <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:1: ALLOWED_REPOS: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:2: ENABLE_RAW_DOWNLOAD: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:3: LISTEN_ADDR: 'export' prefix is ignored by systemd EnvironmentFile and rejected by gitrelay check-config$" <<< "$status_out"
  grep -q '^Summary: failures=0, warnings=3$' <<< "$status_out"
  if grep -q 'secret-repo-do-not-leak' <<< "$status_out"; then
    echo "raw repo value leaked in status output: ${status_out}" >&2
    return 1
  fi
  if grep -q '19999' <<< "$status_out"; then
    echo "raw listen addr value leaked in status output: ${status_out}" >&2
    return 1
  fi
}

test_env_parser_malformed_quotes_warn_without_leaking_values() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local metrics_file="${dir}/metrics.txt"
  local curl_stub="${dir}/stubs/curl-metrics"

  cat > "$metrics_file" <<'EOF'
gitrelay_requests_total 10
gitrelay_active_requests 0
gitrelay_upstream_errors_total 0
gitrelay_uptime_seconds 60
EOF
  cat > "$curl_stub" <<EOF
#!/usr/bin/env bash
cat "${metrics_file}"
EOF
  chmod 0755 "$curl_stub"

  cat > "$envf" <<'EOF'
ENABLE_RAW_DOWNLOAD="secret_unterminated_double
ENABLE_LFS='secret_unterminated_single
ALLOWED_REPOS="octocat/secret_trailing" extra
BLOCKED_REPOS='octocat/secret_single_trail' extra
ENABLE_PUSH="secret_backslash\
EOF

  local feat_out
  feat_out="$("$OPS_SH" feature list --env-file "$envf")"
  grep -q '^ENABLE_RAW_DOWNLOAD=invalid$' <<< "$feat_out"
  grep -q '^ENABLE_LFS=invalid$' <<< "$feat_out"
  grep -q '^ENABLE_PUSH=invalid$' <<< "$feat_out"
  grep -q "^warning: ${envf}:1: ENABLE_RAW_DOWNLOAD: unterminated double-quoted value$" <<< "$feat_out"
  grep -q "^warning: ${envf}:2: ENABLE_LFS: unterminated single-quoted value$" <<< "$feat_out"
  grep -q "^warning: ${envf}:3: ALLOWED_REPOS: unexpected characters after closing double quote$" <<< "$feat_out"
  grep -q "^warning: ${envf}:4: BLOCKED_REPOS: unexpected characters after closing single quote$" <<< "$feat_out"
  grep -q "^warning: ${envf}:5: ENABLE_PUSH: unterminated double-quoted value$" <<< "$feat_out"
  if grep -q 'secret_' <<< "$feat_out"; then
    echo "raw malformed value leaked in feature list output: ${feat_out}" >&2
    return 1
  fi

  local policy_out
  policy_out="$("$OPS_SH" policy list --env-file "$envf")"
  grep -q '^ALLOWED_REPOS=(invalid: unexpected characters after closing double quote)$' <<< "$policy_out"
  grep -q '^BLOCKED_REPOS=(invalid: unexpected characters after closing single quote)$' <<< "$policy_out"
  grep -q '^REPO_POLICY_MODE=invalid$' <<< "$policy_out"
  grep -q "^warning: ${envf}:3: ALLOWED_REPOS: unexpected characters after closing double quote$" <<< "$policy_out"
  grep -q "^warning: ${envf}:4: BLOCKED_REPOS: unexpected characters after closing single quote$" <<< "$policy_out"
  if grep -q 'secret_' <<< "$policy_out"; then
    echo "raw malformed value leaked in policy list output: ${policy_out}" >&2
    return 1
  fi

  local status_out
  status_out="$(CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf" --bin "$bin" --skip-caddy-check)"
  grep -q "^\[WARN\] env: ${envf}:1: ENABLE_RAW_DOWNLOAD: unterminated double-quoted value$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:2: ENABLE_LFS: unterminated single-quoted value$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:3: ALLOWED_REPOS: unexpected characters after closing double quote$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:4: BLOCKED_REPOS: unexpected characters after closing single quote$" <<< "$status_out"
  grep -q "^\[WARN\] env: ${envf}:5: ENABLE_PUSH: unterminated double-quoted value$" <<< "$status_out"
  if grep -q 'secret_' <<< "$status_out"; then
    echo "raw malformed value leaked in status output: ${status_out}" >&2
    return 1
  fi

  # policy allow-clear can recover from a malformed-quote ALLOWED_REPOS line in place
  local envf2="${dir}/gitrelay-recover.env"
  printf 'ALLOWED_REPOS = "octocat/secret_unterminated\n' > "$envf2"
  STUB_ENV_FILE="$envf2" \
  run_ops "$dir" policy allow-clear --env-file "$envf2" --bin "$bin" >/dev/null
  grep -q '^ALLOWED_REPOS=$' "$envf2"
  local allow_count
  allow_count="$(grep -c 'ALLOWED_REPOS' "$envf2")"
  [[ "$allow_count" == "1" ]]
}

test_resolve_listen_addr_rejects_malformed_quotes_and_explicit_empty() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local metrics_file="${dir}/metrics.txt"
  local curl_stub="${dir}/stubs/curl-metrics"

  cat > "$metrics_file" <<'EOF'
gitrelay_requests_total 10
gitrelay_active_requests 0
gitrelay_upstream_errors_total 0
gitrelay_uptime_seconds 60
EOF
  cat > "$curl_stub" <<EOF
#!/usr/bin/env bash
cat "${metrics_file}"
EOF
  chmod 0755 "$curl_stub"

  # 1. Malformed quotes on LISTEN_ADDR fail closed in status and resolve_validated_listen_addr without leaking raw text
  local envf_malformed="${dir}/malformed-listen.env"
  cat > "$envf_malformed" <<'EOF'
LISTEN_ADDR="127.0.0.1:19999_secret_listen
EOF

  local status_out=""
  local status_rc=0
  if status_out="$(CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf_malformed" --bin "$bin" --skip-caddy-check)"; then
    status_rc=0
  else
    status_rc=$?
  fi
  [[ "$status_rc" -ne 0 ]]
  grep -q "^\[WARN\] env: ${envf_malformed}:1: LISTEN_ADDR: unterminated double-quoted value$" <<< "$status_out"
  grep -q '^\[FAIL\] LISTEN_ADDR is not a valid loopback host:port: (invalid: unterminated double-quoted value)$' <<< "$status_out"
  grep -q '^\[FAIL\] gitrelay healthcheck: skipped due to invalid LISTEN_ADDR$' <<< "$status_out"
  if grep -q '19999_secret_listen' <<< "$status_out"; then
    echo "raw malformed LISTEN_ADDR leaked in status output: ${status_out}" >&2
    return 1
  fi

  local feat_err=""
  local feat_rc=0
  if feat_err="$(run_ops "$dir" feature enable --env-file "$envf_malformed" --bin "$bin" raw-download 2>&1)"; then
    feat_rc=0
  else
    feat_rc=$?
  fi
  [[ "$feat_rc" -ne 0 ]]
  grep -q '^error: LISTEN_ADDR is not a valid loopback host:port: (invalid: unterminated double-quoted value)$' <<< "$feat_err"
  if grep -q '19999_secret_listen' <<< "$feat_err"; then
    echo "raw malformed LISTEN_ADDR leaked in feature enable output: ${feat_err}" >&2
    return 1
  fi

  # 2. A later malformed LISTEN_ADDR line overrides an earlier valid LISTEN_ADDR line and fails closed
  local envf_override="${dir}/override-malformed-listen.env"
  cat > "$envf_override" <<'EOF'
LISTEN_ADDR=127.0.0.1:18080
LISTEN_ADDR="127.0.0.1:19999_secret_override
EOF

  status_out=""
  status_rc=0
  if status_out="$(CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf_override" --bin "$bin" --skip-caddy-check)"; then
    status_rc=0
  else
    status_rc=$?
  fi
  [[ "$status_rc" -ne 0 ]]
  grep -q '^\[FAIL\] LISTEN_ADDR is not a valid loopback host:port: (invalid: unterminated double-quoted value)$' <<< "$status_out"
  if grep -q '19999_secret_override' <<< "$status_out"; then
    echo "raw malformed override LISTEN_ADDR leaked in status output: ${status_out}" >&2
    return 1
  fi

  # 3. Explicit empty LISTEN_ADDR= and LISTEN_ADDR="" fail closed instead of falling back to 127.0.0.1:8080
  local empty_case envf_empty
  for empty_case in 'LISTEN_ADDR=' 'LISTEN_ADDR=""'; do
    envf_empty="${dir}/empty-listen.env"
    printf '%s\n' "$empty_case" > "$envf_empty"

    status_out=""
    status_rc=0
    if status_out="$(CURL_BIN="$curl_stub" run_ops "$dir" status --env-file "$envf_empty" --bin "$bin" --skip-caddy-check)"; then
      status_rc=0
    else
      status_rc=$?
    fi
    [[ "$status_rc" -ne 0 ]]
    grep -q '^\[FAIL\] LISTEN_ADDR is not a valid loopback host:port: (empty)$' <<< "$status_out"
    grep -q '^\[FAIL\] gitrelay healthcheck: skipped due to invalid LISTEN_ADDR$' <<< "$status_out"

    feat_err=""
    feat_rc=0
    if feat_err="$(run_ops "$dir" feature enable --env-file "$envf_empty" --bin "$bin" raw-download 2>&1)"; then
      feat_rc=0
    else
      feat_rc=$?
    fi
    [[ "$feat_rc" -ne 0 ]]
    grep -q '^error: LISTEN_ADDR is not a valid loopback host:port: (empty)$' <<< "$feat_err"
  done
}

test_version_and_rollback_restart_errors() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"

  # 1. Multi-line + CRLF --version output is trimmed to first line without CR in rollback
  cat > "${bin}.bak" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  --version)
    printf 'gitrelay v0.1.5 (crlf)\r\nextra second line\n'
    exit 0
    ;;
  healthcheck)
    exit 0
    ;;
  *)
    exit 1
    ;;
esac
EOF
  chmod 0755 "${bin}.bak"

  local out
  out="$(run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env")"
  [[ "$out" == "rolled back: ${bin} (gitrelay v0.1.5 (crlf))" ]]

  # 2. Rollback preserves distinct "during rollback" restart error message
  local err_out=""
  if err_out="$(
    STUB_SYSTEMCTL_RESTART_FAIL=1 \
    run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env" 2>&1
  )"; then
    return 1
  fi
  grep -q 'error: systemctl restart gitrelay failed during rollback' <<< "$err_out"

  # 3. Upgrade preserves stderr capture when downloaded binary fails --version
  local rel_dir="${dir}/release_bad_ver"
  mkdir -p "$rel_dir"
  local bin_name="gitrelay-linux-amd64"
  cat > "${rel_dir}/${bin_name}" <<'EOF'
#!/usr/bin/env bash
echo "boom: exec format mismatch" >&2
exit 1
EOF
  chmod 0755 "${rel_dir}/${bin_name}"
  local sum
  sum="$(sha256sum "${rel_dir}/${bin_name}" | awk '{print $1}')"
  printf '%s  %s\n' "$sum" "$bin_name" > "${rel_dir}/SHA256SUMS"

  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="$rel_dir" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.3.0 2>&1
  )"; then
    return 1
  fi
  grep -q 'downloaded binary failed --version check: boom: exec format mismatch' <<< "$err_out"
}

test_upgrade_and_rollback_lock_timeout() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  make_stub_gitrelay "${bin}.bak" "v0.0.9" "pass"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"

  local flock_stub="${dir}/stubs/flock"
  make_stub_flock "$flock_stub"

  local err_out=""
  if err_out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_FAIL=1 \
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0 2>&1
  )"; then
    return 1
  fi
  grep -q 'timed out waiting for lock' <<< "$err_out"
  "$bin" --version | grep -q 'v0.1.0'
  "${bin}.bak" --version | grep -q 'v0.0.9'
  [[ ! -e "${dir}/systemctl.log" ]]

  if err_out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_FAIL=1 \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env" 2>&1
  )"; then
    return 1
  fi
  grep -q 'timed out waiting for lock' <<< "$err_out"
  "$bin" --version | grep -q 'v0.1.0'
  "${bin}.bak" --version | grep -q 'v0.0.9'
  [[ ! -e "${dir}/systemctl.log" ]]

  FLOCK_BIN="$flock_stub" \
  STUB_FLOCK_LOG="${dir}/flock.log" \
  STUB_ARCH=x86_64 \
  STUB_RELEASE_DIR="${dir}/release" \
  run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0 >/dev/null

  FLOCK_BIN="$flock_stub" \
  STUB_FLOCK_LOG="${dir}/flock.log" \
  run_ops "$dir" rollback --bin "$bin" --env-file "${dir}/missing.env" >/dev/null

  local lock_calls
  lock_calls="$(grep -c '^-w 30 9$' "${dir}/flock.log")"
  [[ "$lock_calls" == "2" ]]
}

test_upgrade_same_version_idempotent_preserves_backup() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  make_stub_gitrelay "${bin}.bak" "v0.1.0" "pass"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"

  local out
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0
  )"
  grep -q '^unchanged:' <<< "$out"
  grep -q 'v0.2.0' <<< "$out"
  "$bin" --version | grep -q 'v0.2.0'
  "${bin}.bak" --version | grep -q 'v0.1.0'
  [[ ! -e "${dir}/systemctl.log" ]]
}

test_feature_idempotent_noop_and_push_max_bytes_update() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  cp "${repo_root}/deploy/gitrelay.caddy" "$caddyfile"

  cat > "$envf" <<'EOF'
# Preserve me
LISTEN_ADDR=127.0.0.1:8080
ENABLE_AUTH_PASSTHROUGH=true
ENABLE_PUSH=true
GIT_PUSH_MAX_BYTES=67108864
ENABLE_RELEASE_DOWNLOAD=true
ENABLE_ARCHIVE_DOWNLOAD=false
EOF
  cp -p "$envf" "${envf}.orig"

  local out
  # 1. Re-enabling already-enabled feature is a no-op
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download
  )"
  grep -q '^unchanged:' <<< "$out"
  cmp -s "$envf" "${envf}.orig"
  if [[ -e "${dir}/systemctl.log" ]] && grep -Eq '^(restart|reload) ' "${dir}/systemctl.log"; then
    echo "did not expect restart/reload on unchanged feature enable" >&2
    return 1
  fi

  # 2. Disabling already-disabled feature is a no-op
  rm -f "${dir}/systemctl.log"
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" archive-download
  )"
  grep -q '^unchanged:' <<< "$out"
  cmp -s "$envf" "${envf}.orig"
  if [[ -e "${dir}/systemctl.log" ]] && grep -Eq '^(restart|reload) ' "${dir}/systemctl.log"; then
    echo "did not expect restart/reload on unchanged feature disable" >&2
    return 1
  fi

  # 3. Re-enabling push with matching --push-max-bytes is a no-op
  rm -f "${dir}/systemctl.log"
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" --push-max-bytes 67108864 push
  )"
  grep -q '^unchanged:' <<< "$out"
  cmp -s "$envf" "${envf}.orig"
  if [[ -e "${dir}/systemctl.log" ]] && grep -Eq '^(restart|reload) ' "${dir}/systemctl.log"; then
    echo "did not expect restart/reload on unchanged push enable" >&2
    return 1
  fi

  # 4. Disabling default-false feature when ENV_FILE does not exist leaves ENV_FILE absent
  rm -f "${dir}/systemctl.log"
  local missing_env="${dir}/absent/gitrelay.env"
  out="$(
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" feature disable --env-file "$missing_env" --bin "$bin" release-download
  )"
  grep -q '^unchanged:' <<< "$out"
  [[ ! -e "$missing_env" ]]
  if [[ -e "${dir}/systemctl.log" ]] && grep -Eq '^(restart|reload) ' "${dir}/systemctl.log"; then
    echo "did not expect restart/reload on unchanged missing-env disable" >&2
    return 1
  fi

  # 5. Updating --push-max-bytes while ENABLE_PUSH is already true still rewrites ENV_FILE and restarts gitrelay
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl.log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "$caddyfile" --push-max-bytes 134217728 push
  )"
  grep -q '^enabled: push ' <<< "$out"
  grep -q '^GIT_PUSH_MAX_BYTES=134217728$' "$envf"
  grep -q '^restart gitrelay$' "${dir}/systemctl.log"
}

test_allow_modify_caddy_reload_and_is_active_rollback() {
  local dir="$1"
  make_common_stubs "$dir"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"

  local flaky_systemctl="${dir}/stubs/systemctl_flaky"
  cat > "$flaky_systemctl" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_SYSTEMCTL_LOG:-}" ]]; then
  echo "$*" >> "$STUB_SYSTEMCTL_LOG"
fi
case "${1:-}" in
  reload|restart)
    if [[ -n "${STUB_FAIL_FIRST_FILE:-}" && ! -f "$STUB_FAIL_FIRST_FILE" ]]; then
      : > "$STUB_FAIL_FIRST_FILE"
      exit 1
    fi
    exit 0
    ;;
  is-active)
    if [[ "${STUB_SYSTEMCTL_ACTIVE:-1}" == "1" ]]; then
      exit 0
    fi
    exit 3
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "$flaky_systemctl"

  # 1. allow-add rolls back Caddyfile and recovers when first reload fails
  local err_out=""
  if err_out="$(
    SYSTEMCTL_BIN="$flaky_systemctl" \
    STUB_FAIL_FIRST_FILE="${dir}/reload_failed_once" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl_reload.log" \
    run_ops "$dir" allow-add --caddyfile "$caddyfile" 198.51.100.20 2>&1
  )"; then
    return 1
  fi
  grep -q 'systemctl reload caddy failed' <<< "$err_out"
  grep -q 'caddy recovered' <<< "$err_out"
  cmp -s "$caddyfile" "${caddyfile}.bak.ops"
  local reload_calls
  reload_calls="$(grep -c '^reload caddy$' "${dir}/systemctl_reload.log")"
  [[ "$reload_calls" == "2" ]]
  grep -q '^is-active --quiet caddy$' "${dir}/systemctl_reload.log"

  # 2. allow-add --restart rolls back Caddyfile and recovers when first restart fails
  if err_out="$(
    SYSTEMCTL_BIN="$flaky_systemctl" \
    STUB_FAIL_FIRST_FILE="${dir}/restart_failed_once" \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl_restart.log" \
    run_ops "$dir" allow-add --caddyfile "$caddyfile" --restart 198.51.100.20 2>&1
  )"; then
    return 1
  fi
  grep -q 'systemctl restart caddy failed' <<< "$err_out"
  grep -q 'caddy recovered' <<< "$err_out"
  cmp -s "$caddyfile" "${caddyfile}.bak.ops"
  local restart_calls
  restart_calls="$(grep -c '^restart caddy$' "${dir}/systemctl_restart.log")"
  [[ "$restart_calls" == "2" ]]

  # 3. allow-remove rolls back Caddyfile and reports manual intervention when is-active stays failed
  run_ops "$dir" allow-add --caddyfile "$caddyfile" 198.51.100.20 >/dev/null
  if err_out="$(
    STUB_SYSTEMCTL_ACTIVE=0 \
    STUB_SYSTEMCTL_LOG="${dir}/systemctl_inactive.log" \
    run_ops "$dir" allow-remove --caddyfile "$caddyfile" 198.51.100.20 2>&1
  )"; then
    return 1
  fi
  grep -q 'caddy is not active after reload' <<< "$err_out"
  grep -q 'manual intervention required' <<< "$err_out"
  cmp -s "$caddyfile" "${caddyfile}.bak.ops"
  local list_out
  list_out="$("$OPS_SH" allow-list --caddyfile "$caddyfile")"
  grep -q '198.51.100.20' <<< "$list_out"
}

test_status_skip_caddy_check() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_AUTH_PASSTHROUGH=false
EOF

  # Custom systemctl stub: gitrelay is active, caddy is inactive/missing
  local systemctl_stub="${dir}/stubs/systemctl_nocaddy"
  make_stub_systemctl_nocaddy "$systemctl_stub"

  # Custom curl stub serving loopback /metrics payload
  local curl_stub="${dir}/stubs/curl_metrics"
  make_stub_curl_metrics "$curl_stub" 42 1 0 3600

  # Custom ss stub that fails if invoked when Caddy checks are skipped
  local ss_stub="${dir}/stubs/ss_fail"
  make_stub_ss_fail "$ss_stub"

  # 1. With --skip-caddy-check on a host without Caddy, status exits 0, keeps all gitrelay checks, and emits no hint
  local out
  out="$(
    SYSTEMCTL_BIN="$systemctl_stub" \
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --bin "$bin" --env-file "$envf" --caddyfile "${dir}/missing.caddy"
  )"
  grep -q '^\[OK\] systemd gitrelay: active$' <<< "$out"
  grep -q '^\[INFO\] caddy: skipped systemd unit, :443 listener, and Caddyfile allowlist checks (--skip-caddy-check)$' <<< "$out"
  grep -q '^\[OK\] version: gitrelay v0.2.0 ' <<< "$out"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] gitrelay healthcheck (127.0.0.1:8080): passed$' <<< "$out"
  grep -q '^\[OK\] metrics (http://127.0.0.1:8080/metrics): requests=42 active=1 upstream_errors=0 uptime_s=3600$' <<< "$out"
  grep -q '^\[OK\] journalctl (last 200 lines): 0 recent error/warn entries$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"
  if grep -q '^\[INFO\] hint:' <<< "$out"; then
    return 1
  fi

  # 2. Without --skip-caddy-check on the same host without Caddy, default status still fails and prints one hint before Summary
  local fail_out=""
  if fail_out="$(
    SYSTEMCTL_BIN="$systemctl_stub" \
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --bin "$bin" --env-file "$envf" --caddyfile "${dir}/missing.caddy" 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] systemd caddy: inactive$' <<< "$fail_out"
  grep -q '^\[FAIL\] Caddyfile allowlist ' <<< "$fail_out"
  grep -q '^\[INFO\] hint:.*--skip-caddy-check.*SKIP_CADDY_CHECK=true' <<< "$fail_out"
  local hint_line summary_line
  hint_line="$(grep -n '^\[INFO\] hint:' <<< "$fail_out" | head -n 1 | cut -d: -f1)"
  summary_line="$(grep -n '^Summary:' <<< "$fail_out" | head -n 1 | cut -d: -f1)"
  [[ -n "$hint_line" && -n "$summary_line" ]]
  (( hint_line < summary_line ))
  (( $(grep -c '^\[INFO\] hint:' <<< "$fail_out") == 1 ))
}

test_skip_caddy_check_rejected_on_unsupported_subcommands() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"

  local err_out=""
  if err_out="$("$OPS_SH" allow-list --caddyfile "$caddyfile" --skip-caddy-check 2>&1)"; then
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature$' <<< "$err_out"

  if err_out="$("$OPS_SH" allow-add --caddyfile "$caddyfile" --skip-caddy-check 198.51.100.20 2>&1)"; then
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature$' <<< "$err_out"

  if err_out="$("$OPS_SH" allow-remove --caddyfile "$caddyfile" --skip-caddy-check 203.0.113.10 2>&1)"; then
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature$' <<< "$err_out"

  if err_out="$("$OPS_SH" upgrade --skip-caddy-check v0.2.0 2>&1)"; then
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature$' <<< "$err_out"

  if err_out="$("$OPS_SH" rollback --skip-caddy-check 2>&1)"; then
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature$' <<< "$err_out"

  # feature list and feature disable accept --skip-caddy-check uniformly as a no-op
  local out
  out="$("$OPS_SH" feature list --env-file "$envf" --skip-caddy-check)"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=false (default)$' <<< "$out"

  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature disable --env-file "$envf" --bin "$bin" --skip-caddy-check auth-passthrough
  )"
  grep -q '^unchanged: auth-passthrough already disabled ' <<< "$out"
}

test_skip_caddy_check_env_override_and_validation() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_AUTH_PASSTHROUGH=false
EOF

  local systemctl_stub="${dir}/stubs/systemctl_nocaddy"
  make_stub_systemctl_nocaddy "$systemctl_stub"

  local curl_stub="${dir}/stubs/curl_metrics"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  local ss_stub="${dir}/stubs/ss_fail"
  make_stub_ss_fail "$ss_stub"

  # 1. SKIP_CADDY_CHECK=true and SKIP_CADDY_CHECK=1 work on status without --skip-caddy-check
  local out
  out="$(
    SKIP_CADDY_CHECK=true \
    SYSTEMCTL_BIN="$systemctl_stub" \
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --bin "$bin" --env-file "$envf" --caddyfile "${dir}/missing.caddy"
  )"
  grep -q '^\[INFO\] caddy: skipped ' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  out="$(
    SKIP_CADDY_CHECK=1 \
    SYSTEMCTL_BIN="$systemctl_stub" \
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --bin "$bin" --env-file "$envf" --caddyfile "${dir}/missing.caddy"
  )"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # 2. SKIP_CADDY_CHECK=TRUE works on feature enable auth-passthrough without a Caddyfile
  out="$(
    SKIP_CADDY_CHECK=TRUE \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" auth-passthrough
  )"
  grep -q '^enabled: auth-passthrough ' <<< "$out"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=true$' "$envf"

  # 3. SKIP_CADDY_CHECK=0 still enforces Caddy log redaction on feature enable push
  if SKIP_CADDY_CHECK=0 \
     STUB_ENV_FILE="$envf" \
     run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" --caddyfile "${dir}/missing.caddy" push >/dev/null 2>&1; then
    return 1
  fi

  # 4. Invalid SKIP_CADDY_CHECK values fail with a clear error
  local err_out=""
  if err_out="$(SKIP_CADDY_CHECK=yes "$OPS_SH" feature list --env-file "$envf" 2>&1)"; then
    return 1
  fi
  grep -q "invalid SKIP_CADDY_CHECK 'yes'" <<< "$err_out"

  # 5. Exported SKIP_CADDY_CHECK=true does not break upgrade or allow-list
  prepare_release_dir "${dir}/release" "amd64" "v0.3.0" "pass"
  out="$(
    SKIP_CADDY_CHECK=true \
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --base-url "https://relay.example.com/releases/v0.3.0" v0.3.0
  )"
  grep -q '^upgraded: ' <<< "$out"

  out="$(SKIP_CADDY_CHECK=true "$OPS_SH" allow-list --caddyfile "$caddyfile")"
  grep -q '203.0.113.10' <<< "$out"
}

test_status_hint_on_443_warning_only_and_silent_when_caddy_ok() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
EOF

  local curl_stub="${dir}/stubs/curl_metrics"
  make_stub_curl_metrics "$curl_stub" 5 0 0 30

  local ss_warn="${dir}/stubs/ss_warn"
  make_stub_ss_listen "$ss_warn" 'LISTEN 0 4096 *:443 *:* users:(("nginx",pid=100,fd=6))'

  local ss_ok="${dir}/stubs/ss_ok"
  make_stub_ss_listen "$ss_ok" 'LISTEN 0 4096 *:443 *:* users:(("caddy",pid=200,fd=6))'

  # 1. When systemd caddy and Caddyfile are OK but :443 warns, status exits 0 with 1 warning and emits the hint
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_warn" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --bin "$bin" --env-file "$envf" --caddyfile "$caddyfile"
  )"
  grep -q '^\[INFO\] hint:.*--skip-caddy-check.*SKIP_CADDY_CHECK=true' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 2. When all Caddy checks pass, no hint is emitted
  out="$(
    CURL_BIN="$curl_stub" \
    SS_BIN="$ss_ok" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --bin "$bin" --env-file "$envf" --caddyfile "$caddyfile"
  )"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"
  if grep -q '^\[INFO\] hint:' <<< "$out"; then
    return 1
  fi
}

prepare_ops_bundle_in_release() {
  local rel_dir="$1"
  local ops_body="$2"
  local corrupt_sum="${3:-0}"
  local bundle_stage="${rel_dir}/.ops-bundle-stage"
  rm -rf "$bundle_stage"
  mkdir -p "${bundle_stage}/scripts" "${bundle_stage}/deploy"
  printf '%s\n' "$ops_body" > "${bundle_stage}/scripts/ops.sh"
  chmod 0755 "${bundle_stage}/scripts/ops.sh"
  cp "${repo_root}/deploy/gitrelay.service" "${bundle_stage}/deploy/"
  cp "${repo_root}/deploy/gitrelay.env.example" "${bundle_stage}/deploy/"
  cp "${repo_root}/deploy/gitrelay.caddy" "${bundle_stage}/deploy/"
  cp "${repo_root}/deploy/gitrelay.nginx.conf" "${bundle_stage}/deploy/"
  tar -czf "${rel_dir}/gitrelay-ops.tar.gz" -C "$bundle_stage" \
    deploy/gitrelay.caddy \
    deploy/gitrelay.env.example \
    deploy/gitrelay.nginx.conf \
    deploy/gitrelay.service \
    scripts/ops.sh
  rm -rf "$bundle_stage"

  local ops_sum
  ops_sum="$(sha256sum "${rel_dir}/gitrelay-ops.tar.gz" | awk '{print $1}')"
  if [[ "$corrupt_sum" == "1" ]]; then
    ops_sum="1111111111111111111111111111111111111111111111111111111111111111"
  fi
  printf '%s  gitrelay-ops.tar.gz\n' "$ops_sum" >> "${rel_dir}/SHA256SUMS"
}

test_upgrade_with_ops_success_and_env_override() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local ops_target="${dir}/installed/ops.sh"
  mkdir -p "$(dirname "$ops_target")"
  printf '#!/usr/bin/env bash\necho "old-ops-v1"\n' > "$ops_target"
  chmod 0755 "$ops_target"
  echo "LISTEN_ADDR=127.0.0.1:18080" > "$envf"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "new-ops-v2"' 0

  # 1. Explicit --with-ops --ops-path upgrades binary and ops.sh with .bak backup
  local out
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops --ops-path "$ops_target" v0.2.0
  )"
  grep -q '^upgraded: ' <<< "$out"
  grep -q '^upgraded ops script: ' <<< "$out"
  "$bin" --version | grep -q 'v0.2.0'
  [[ -x "$ops_target" ]]
  grep -q 'new-ops-v2' "$ops_target"
  [[ -x "${ops_target}.bak" ]]
  grep -q 'old-ops-v1' "${ops_target}.bak"

  # 2. Re-running at same version is idempotent and preserves .bak
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops --ops-path "$ops_target" v0.2.0
  )"
  grep -q '^unchanged: ' <<< "$out"
  grep -q '^unchanged ops script: ' <<< "$out"
  grep -q 'old-ops-v1' "${ops_target}.bak"

  # 3. OPS_SCRIPT_PATH env override works with --with-ops
  local ops_env_target="${dir}/env-installed/ops.sh"
  mkdir -p "$(dirname "$ops_env_target")"
  printf '#!/usr/bin/env bash\necho "env-old"\n' > "$ops_env_target"
  chmod 0755 "$ops_env_target"
  out="$(
    OPS_SCRIPT_PATH="$ops_env_target" \
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops v0.2.0
  )"
  grep -q '^upgraded ops script: ' <<< "$out"
  grep -q 'new-ops-v2' "$ops_env_target"
  grep -q 'env-old' "${ops_env_target}.bak"
}

test_upgrade_with_ops_templates_dir_and_etc_guard() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  local tpl_dir="${dir}/staged-templates"
  printf '#!/usr/bin/env bash\necho "old"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "new"' 0

  # 1. Protected /etc/* live paths, '..' traversal after non-existent components, and symlinks to /etc must be rejected before any changes
  local etc_link="${dir}/etc-link"
  ln -s /etc "$etc_link"
  local bad_dir
  for bad_dir in \
    /etc/systemd/system \
    /etc/gitrelay \
    /etc/caddy \
    /etc/nginx \
    /etc/caddy/sub \
    /tmp/missing/../../etc/caddy \
    "${dir}/missing/../../etc/gitrelay" \
    "../etc/nginx" \
    ".." \
    "${etc_link}/caddy"; do
    if STUB_ARCH=x86_64 \
       STUB_RELEASE_DIR="${dir}/release" \
       run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" --templates-dir "$bad_dir" v0.2.0 >/dev/null 2>&1; then
      return 1
    fi
  done
  "$bin" --version | grep -q 'v0.1.0'
  grep -q 'old' "$ops_target"

  # 2. Safe --templates-dir stages all four deploy templates with mode 0644
  local out
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" --templates-dir "$tpl_dir" v0.2.0
  )"
  grep -q '^staged deploy templates: ' <<< "$out"
  local f mode
  for f in gitrelay.service gitrelay.env.example gitrelay.caddy gitrelay.nginx.conf; do
    [[ -f "${tpl_dir}/${f}" ]]
    mode="$(stat -c '%a' "${tpl_dir}/${f}")"
    [[ "$mode" == "644" ]]
    cmp -s "${repo_root}/deploy/${f}" "${tpl_dir}/${f}"
  done
}

test_upgrade_with_ops_checksum_mismatch_rejected() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  printf '#!/usr/bin/env bash\necho "keep-me"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "corrupt"' 1

  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" v0.2.0 2>&1
  )"; then
    return 1
  fi
  grep -q 'SHA256 checksum verification failed for gitrelay-ops.tar.gz' <<< "$err_out"
  grep -q 'keep-me' "$ops_target"
  [[ ! -e "${ops_target}.bak" ]]
}

test_upgrade_with_ops_bash_syntax_failure_preserves_script() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  printf '#!/usr/bin/env bash\necho "good-script"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\nif true; then\n  echo "missing fi"' 0

  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" v0.2.0 2>&1
  )"; then
    return 1
  fi
  grep -q 'syntax check failed' <<< "$err_out"
  grep -q 'good-script' "$ops_target"
  [[ ! -e "${ops_target}.bak" ]]
}

test_upgrade_with_ops_rejects_path_traversal() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  local tpl_dir="${dir}/staged-templates"
  printf '#!/usr/bin/env bash\necho "safe-script"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "valid"' 0

  # Stub tar -tzf to return path traversal entries before extraction
  local tar_stub="${dir}/stubs/tar_bad"
  cat > "$tar_stub" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "-tzf" ]]; then
  printf '%s\n' "${STUB_TAR_BAD_ENTRY}"
  exit 0
fi
echo "tar extraction should not have been called" >&2
exit 99
EOF
  chmod 0755 "$tar_stub"

  local bad_entry err_out
  for bad_entry in "../escape.sh" "scripts/../../escape.sh" "/etc/passwd"; do
    if err_out="$(
      TAR_BIN="$tar_stub" \
      STUB_TAR_BAD_ENTRY="$bad_entry" \
      STUB_ARCH=x86_64 \
      STUB_RELEASE_DIR="${dir}/release" \
      run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" v0.2.0 2>&1
    )"; then
      return 1
    fi
    grep -q 'unsafe path in ops bundle archive' <<< "$err_out"
    grep -q 'safe-script' "$ops_target"
    [[ ! -e "${ops_target}.bak" ]]
  done

  # Spy tar wrapper that delegates inspection (-tzf/-tzvf) to real tar but fails if extraction is ever invoked
  local tar_no_extract="${dir}/stubs/tar_no_extract"
  cat > "$tar_no_extract" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  -tzf|-tzvf|--version)
    exec tar "$@"
    ;;
  *)
    echo "tar extraction should not have been called: $*" >&2
    exit 99
    ;;
esac
EOF
  chmod 0755 "$tar_no_extract"

  local canary_dir="${dir}/canary-secret-dir"
  mkdir -p "$canary_dir"
  printf 'TOP_SECRET_CANARY\n' > "${canary_dir}/canary.txt"
  chmod 0600 "${canary_dir}/canary.txt"

  local ext_scripts_dir="${dir}/external-scripts"
  mkdir -p "$ext_scripts_dir"
  printf '#!/usr/bin/env bash\necho "pwned-ops"\n' > "${ext_scripts_dir}/ops.sh"
  chmod 0755 "${ext_scripts_dir}/ops.sh"

  local base_sums="${dir}/release/SHA256SUMS.base"
  grep -v 'gitrelay-ops\.tar\.gz$' "${dir}/release/SHA256SUMS" > "$base_sums"

  local case_name stage_dir ops_sum expected_err
  for case_name in deploy_dir_symlink scripts_dir_symlink leaf_deploy_symlink leaf_ops_symlink hardlink_entry unexpected_path; do
    stage_dir="${dir}/malicious-${case_name}"
    rm -rf "$stage_dir" "$tpl_dir"
    mkdir -p "$stage_dir"

    case "$case_name" in
      deploy_dir_symlink)
        mkdir -p "${stage_dir}/scripts"
        printf '#!/usr/bin/env bash\necho "malicious-ops"\n' > "${stage_dir}/scripts/ops.sh"
        chmod 0755 "${stage_dir}/scripts/ops.sh"
        ln -s "$canary_dir" "${stage_dir}/deploy"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts/ops.sh deploy
        expected_err="disallowed entry type 'l'"
        ;;
      scripts_dir_symlink)
        mkdir -p "${stage_dir}/deploy"
        printf 'template\n' > "${stage_dir}/deploy/gitrelay.caddy"
        ln -s "$ext_scripts_dir" "${stage_dir}/scripts"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts deploy/gitrelay.caddy
        expected_err="disallowed entry type 'l'"
        ;;
      leaf_deploy_symlink)
        mkdir -p "${stage_dir}/scripts" "${stage_dir}/deploy"
        printf '#!/usr/bin/env bash\necho "malicious-ops"\n' > "${stage_dir}/scripts/ops.sh"
        chmod 0755 "${stage_dir}/scripts/ops.sh"
        ln -s "${canary_dir}/canary.txt" "${stage_dir}/deploy/canary.txt"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts/ops.sh deploy/canary.txt
        expected_err="disallowed entry type 'l'"
        ;;
      leaf_ops_symlink)
        mkdir -p "${stage_dir}/scripts" "${stage_dir}/deploy"
        ln -s "${ext_scripts_dir}/ops.sh" "${stage_dir}/scripts/ops.sh"
        printf 'template\n' > "${stage_dir}/deploy/gitrelay.caddy"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts/ops.sh deploy/gitrelay.caddy
        expected_err="disallowed entry type 'l'"
        ;;
      hardlink_entry)
        mkdir -p "${stage_dir}/scripts" "${stage_dir}/deploy"
        printf '#!/usr/bin/env bash\necho "malicious-ops"\n' > "${stage_dir}/scripts/ops.sh"
        chmod 0755 "${stage_dir}/scripts/ops.sh"
        ln "${stage_dir}/scripts/ops.sh" "${stage_dir}/deploy/hardlink.conf"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts/ops.sh deploy/hardlink.conf
        expected_err="disallowed entry type 'h'"
        ;;
      unexpected_path)
        mkdir -p "${stage_dir}/scripts" "${stage_dir}/deploy/sub"
        printf '#!/usr/bin/env bash\necho "malicious-ops"\n' > "${stage_dir}/scripts/ops.sh"
        chmod 0755 "${stage_dir}/scripts/ops.sh"
        printf 'nested\n' > "${stage_dir}/deploy/sub/nested.conf"
        tar -czf "${dir}/release/gitrelay-ops.tar.gz" -C "$stage_dir" scripts/ops.sh deploy/sub/nested.conf
        expected_err="unexpected path in ops bundle archive"
        ;;
    esac

    cp "$base_sums" "${dir}/release/SHA256SUMS"
    ops_sum="$(sha256sum "${dir}/release/gitrelay-ops.tar.gz" | awk '{print $1}')"
    printf '%s  gitrelay-ops.tar.gz\n' "$ops_sum" >> "${dir}/release/SHA256SUMS"

    if err_out="$(
      TAR_BIN="$tar_no_extract" \
      STUB_ARCH=x86_64 \
      STUB_RELEASE_DIR="${dir}/release" \
      run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" --templates-dir "$tpl_dir" v0.2.0 2>&1
    )"; then
      echo "expected failure for malicious tarball case: ${case_name}" >&2
      return 1
    fi
    if ! grep -q "$expected_err" <<< "$err_out"; then
      echo "unexpected error for ${case_name}: ${err_out}" >&2
      return 1
    fi
    if grep -q 'tar extraction should not have been called' <<< "$err_out"; then
      echo "tar extraction was invoked for malicious tarball case: ${case_name}" >&2
      return 1
    fi
    grep -q 'safe-script' "$ops_target" || return 1
    [[ ! -e "${ops_target}.bak" ]] || return 1
    [[ ! -e "$tpl_dir" ]] || return 1
  done
}

test_upgrade_with_ops_skips_ops_on_binary_failure() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  printf '#!/usr/bin/env bash\necho "untouched-ops"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "should-not-install"' 0

  if STUB_ARCH=x86_64 \
     STUB_RELEASE_DIR="${dir}/release" \
     run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --with-ops --ops-path "$ops_target" v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  "$bin" --version | grep -q 'v0.1.0'
  grep -q 'untouched-ops' "$ops_target"
  [[ ! -e "${ops_target}.bak" ]]
}

test_upgrade_default_binary_only_and_hint() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local ops_target="${dir}/ops.sh"
  printf '#!/usr/bin/env bash\necho "stay-old"\n' > "$ops_target"
  chmod 0755 "$ops_target"

  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  # List gitrelay-ops.tar.gz in SHA256SUMS without creating the file to prove default upgrade does not download it
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  gitrelay-ops.tar.gz\n' >> "${dir}/release/SHA256SUMS"

  local out
  out="$(
    OPS_SCRIPT_PATH="$ops_target" \
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" v0.2.0
  )"
  grep -q '^upgraded: ' <<< "$out"
  grep -q '^hint: .*--with-ops' <<< "$out"
  "$bin" --version | grep -q 'v0.2.0'
  grep -q 'stay-old' "$ops_target"
  [[ ! -e "${ops_target}.bak" ]]
}

test_upgrade_with_ops_flag_validation() {
  local dir="$1"
  local caddyfile="${dir}/Caddyfile"
  sed 's/<ALLOWED_CLIENT_IP>/203.0.113.10/' "${repo_root}/deploy/gitrelay.caddy" > "$caddyfile"

  # --ops-path and --templates-dir require --with-ops
  if "$OPS_SH" upgrade --ops-path "${dir}/ops.sh" v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  if "$OPS_SH" upgrade --templates-dir "${dir}/tpl" v0.2.0 >/dev/null 2>&1; then
    return 1
  fi
  # --with-ops rejected on non-upgrade subcommands
  if "$OPS_SH" allow-list --caddyfile "$caddyfile" --with-ops >/dev/null 2>&1; then
    return 1
  fi
  if "$OPS_SH" status --with-ops >/dev/null 2>&1; then
    return 1
  fi
  if "$OPS_SH" rollback --with-ops >/dev/null 2>&1; then
    return 1
  fi
  if "$OPS_SH" feature list --with-ops >/dev/null 2>&1; then
    return 1
  fi
}

test_status_surfaces_healthcheck_stderr() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "fail"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
EOF

  local curl_stub="${dir}/stubs/curl_metrics"
  make_stub_curl_metrics "$curl_stub" 1 0 0 10

  # 1. Multi-line stderr with CRLF, extra whitespace, and trailing blank line collapses to last non-empty line; stdout is ignored
  local err_msg=$'first warning line\n  healthcheck:\tdial tcp 127.0.0.1:8080:   connect: connection refused  \r\n   \n'
  local out=""
  if out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    STUB_HC_STDOUT="ignored stdout noise" \
    STUB_HC_STDERR="$err_msg" \
    run_ops "$dir" status --skip-caddy-check --bin "$bin" --env-file "$envf" 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] gitrelay healthcheck (127\.0\.0\.1:8080): failed (healthcheck: dial tcp 127\.0\.0\.1:8080: connect: connection refused)$' <<< "$out"
  if grep -q 'ignored stdout noise' <<< "$out"; then
    return 1
  fi

  # 2. Empty healthcheck stderr keeps exact generic failure line
  out=""
  if out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --bin "$bin" --env-file "$envf" 2>&1
  )"; then
    return 1
  fi
  grep -q '^\[FAIL\] gitrelay healthcheck (127\.0\.0\.1:8080): failed$' <<< "$out"
}

test_wait_healthy_exhaustion_stderr_and_journal_tail() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"

  local jfile="${dir}/journal.out"
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"line 1 old"}
{"level":"INFO","msg":"line 2 old"}
{"level":"ERROR","msg":"line 3 startup error"}
{"level":"ERROR","msg":"line 4 bind error"}
{"level":"ERROR","msg":"line 5 retry"}
{"level":"ERROR","msg":"line 6 config"}
{"level":"ERROR","msg":"line 7 service stopped"}
EOF

  # 1. Exhaustion surfaces last stderr line, passes --since to journalctl, and bounds journalctl tail to last 5 lines
  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_HC_LOG="${dir}/hc.log" \
    STUB_HC_STDERR="healthcheck: status 503 Service Unavailable" \
    STUB_JOURNAL_FILE="$jfile" \
    STUB_JOURNAL_LOG="${dir}/journal.args" \
    HEALTHCHECK_ATTEMPTS=3 \
    HEALTHCHECK_INTERVAL=0 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0 2>&1
  )"; then
    return 1
  fi
  local hc_count
  hc_count="$(wc -l < "${dir}/hc.log" | tr -d ' ')"
  [[ "$hc_count" == "3" ]]
  grep -q 'error: gitrelay healthcheck (127\.0\.0\.1:8080) failed after 3 attempts: healthcheck: status 503 Service Unavailable' <<< "$err_out"
  grep -q 'recent gitrelay journalctl output:' <<< "$err_out"
  grep -q 'line 3 startup error' <<< "$err_out"
  grep -q 'line 7 service stopped' <<< "$err_out"
  if grep -q 'line 2 old' <<< "$err_out"; then
    return 1
  fi
  grep -q -- '--since ' "${dir}/journal.args"

  # 2. Missing journalctl and empty stderr do not fail under set -euo pipefail
  setup_stub_env "$dir" "v0.1.0" "pass"
  err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    JOURNALCTL_BIN="${dir}/nonexistent-journalctl" \
    HEALTHCHECK_ATTEMPTS=2 \
    HEALTHCHECK_INTERVAL=0 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0 2>&1
  )"; then
    return 1
  fi
  grep -q '^error: gitrelay healthcheck (127\.0\.0\.1:8080) failed after 2 attempts$' <<< "$err_out"
  if grep -q 'recent gitrelay journalctl output:' <<< "$err_out"; then
    return 1
  fi
}

test_wait_healthy_breaks_early_on_failed_state() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"

  local jfile="${dir}/journal.out"
  cat > "$jfile" <<'EOF'
{"level":"ERROR","msg":"service stopped","error":"ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true"}
EOF

  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_STATE="failed" \
    STUB_HC_LOG="${dir}/hc.log" \
    STUB_HC_STDERR="healthcheck: dial tcp 127.0.0.1:8080: connect: connection refused" \
    STUB_JOURNAL_FILE="$jfile" \
    HEALTHCHECK_ATTEMPTS=5 \
    HEALTHCHECK_INTERVAL=0 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0 2>&1
  )"; then
    return 1
  fi
  local hc_count
  hc_count="$(wc -l < "${dir}/hc.log" | tr -d ' ')"
  [[ "$hc_count" == "1" ]]
  grep -q 'error: gitrelay service entered failed state after 1 healthcheck attempt(s) (127\.0\.0\.1:8080): healthcheck: dial tcp 127\.0\.0\.1:8080: connect: connection refused' <<< "$err_out"
  grep -q 'ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true' <<< "$err_out"
}

test_wait_healthy_continues_polling_on_activating_state() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "fail"

  # 1. Persistent activating state does NOT break early; polls all 4 attempts
  local err_out=""
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_SYSTEMCTL_STATE="activating" \
    STUB_HC_LOG="${dir}/hc_exhaust.log" \
    STUB_HC_STDERR="healthcheck: dial tcp 127.0.0.1:8080: connect: connection refused" \
    HEALTHCHECK_ATTEMPTS=4 \
    HEALTHCHECK_INTERVAL=0 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0 2>&1
  )"; then
    return 1
  fi
  local hc_count
  hc_count="$(wc -l < "${dir}/hc_exhaust.log" | tr -d ' ')"
  [[ "$hc_count" == "4" ]]
  grep -q 'error: gitrelay healthcheck (127\.0\.0\.1:8080) failed after 4 attempts: healthcheck: dial tcp 127\.0\.0\.1:8080: connect: connection refused' <<< "$err_out"

  # 2. Transient activating state that recovers on attempt 3 succeeds
  setup_stub_env "$dir" "v0.1.0" "pass"
  local systemctl_recover="${dir}/stubs/systemctl_recover"
  cat > "$systemctl_recover" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  restart)
    exit 0
    ;;
  is-active)
    if [[ "${2:-}" == "--quiet" ]]; then
      exit 0
    fi
    echo "activating"
    exit 3
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "$systemctl_recover"

  local ok_out=""
  ok_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    SYSTEMCTL_BIN="$systemctl_recover" \
    STUB_HC_LOG="${dir}/hc_recover.log" \
    STUB_HC_PASS_AFTER=3 \
    STUB_HC_STDERR="healthcheck: dial tcp 127.0.0.1:8080: connect: connection refused" \
    HEALTHCHECK_ATTEMPTS=5 \
    HEALTHCHECK_INTERVAL=0 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "${dir}/missing.env" --no-rollback v0.2.0
  )"
  hc_count="$(wc -l < "${dir}/hc_recover.log" | tr -d ' ')"
  [[ "$hc_count" == "3" ]]
  grep -q '^upgraded: .* (gitrelay v0\.2\.0 ' <<< "$ok_out"
}

test_upgrade_latest_alias_and_base_url() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local ops_target="${dir}/ops-installed.sh"
  echo "LISTEN_ADDR=127.0.0.1:18080" > "$envf"
  prepare_release_dir "${dir}/release" "amd64" "v0.3.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "ops-latest"' 0

  # 1. upgrade latest without --base-url resolves to /releases/latest/download for binary, SHA256SUMS, and ops bundle
  local curl_log="${dir}/curl-latest.log"
  local out
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_CURL_LOG="$curl_log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops --ops-path "$ops_target" latest
  )"
  grep -q '^upgraded: ' <<< "$out"
  grep -q '^upgraded ops script: ' <<< "$out"
  "$bin" --version | grep -q 'v0.3.0'
  grep -q 'https://github.com/staryxchen/gitrelay/releases/latest/download/gitrelay-linux-amd64$' "$curl_log"
  grep -q 'https://github.com/staryxchen/gitrelay/releases/latest/download/SHA256SUMS$' "$curl_log"
  grep -q 'https://github.com/staryxchen/gitrelay/releases/latest/download/gitrelay-ops.tar.gz$' "$curl_log"
  if grep -q '/releases/download/latest/' "$curl_log"; then
    echo "unexpected /releases/download/latest/ URL in curl log" >&2
    return 1
  fi

  # 2. upgrade latest with explicit --base-url preserves --base-url unchanged
  local curl_custom_log="${dir}/curl-custom-base.log"
  prepare_release_dir "${dir}/release-custom" "amd64" "v0.4.0" "pass"
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release-custom" \
    STUB_CURL_LOG="$curl_custom_log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --base-url "https://relay.example.com/mirror/latest/" latest
  )"
  grep -q '^upgraded: ' <<< "$out"
  "$bin" --version | grep -q 'v0.4.0'
  grep -q 'https://relay.example.com/mirror/latest/gitrelay-linux-amd64$' "$curl_custom_log"
  grep -q 'https://relay.example.com/mirror/latest/SHA256SUMS$' "$curl_custom_log"

  # 3. explicit version tag still uses /releases/download/<version>
  local curl_tag_log="${dir}/curl-tag.log"
  prepare_release_dir "${dir}/release-tag" "amd64" "v0.5.0" "pass"
  out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release-tag" \
    STUB_CURL_LOG="$curl_tag_log" \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" v0.5.0
  )"
  grep -q '^upgraded: ' <<< "$out"
  grep -q 'https://github.com/staryxchen/gitrelay/releases/download/v0.5.0/gitrelay-linux-amd64$' "$curl_tag_log"
  grep -q 'https://github.com/staryxchen/gitrelay/releases/download/v0.5.0/SHA256SUMS$' "$curl_tag_log"
}

test_upgrade_curl_timeouts_default_custom_and_validation() {
  local dir="$1"
  setup_stub_env "$dir" "v0.1.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local ops_target="${dir}/ops-installed.sh"
  echo "LISTEN_ADDR=127.0.0.1:18080" > "$envf"
  prepare_release_dir "${dir}/release" "amd64" "v0.2.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release" $'#!/usr/bin/env bash\necho "ops-v2"' 0

  # 1. Default timeouts (15 / 300) passed to binary, SHA256SUMS, and ops bundle curl calls
  local default_log="${dir}/curl-default-timeout.log"
  STUB_ARCH=x86_64 \
  STUB_RELEASE_DIR="${dir}/release" \
  STUB_CURL_LOG="$default_log" \
  run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops --ops-path "$ops_target" v0.2.0 >/dev/null
  [[ "$(wc -l < "$default_log" | tr -d ' ')" == "3" ]]
  [[ "$(grep -c -- '--connect-timeout 15 --max-time 300' "$default_log")" == "3" ]]

  # 2. Custom CURL_CONNECT_TIMEOUT and CURL_MAX_TIME passed to all upgrade curl calls
  local custom_log="${dir}/curl-custom-timeout.log"
  prepare_release_dir "${dir}/release-v3" "amd64" "v0.3.0" "pass"
  prepare_ops_bundle_in_release "${dir}/release-v3" $'#!/usr/bin/env bash\necho "ops-v3"' 0
  STUB_ARCH=x86_64 \
  STUB_RELEASE_DIR="${dir}/release-v3" \
  STUB_CURL_LOG="$custom_log" \
  CURL_CONNECT_TIMEOUT=7 \
  CURL_MAX_TIME=45 \
  run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" --with-ops --ops-path "$ops_target" v0.3.0 >/dev/null
  [[ "$(wc -l < "$custom_log" | tr -d ' ')" == "3" ]]
  [[ "$(grep -c -- '--connect-timeout 7 --max-time 45' "$custom_log")" == "3" ]]

  # 3. Invalid timeout values (empty string, zero, leading zero, negative, non-numeric, float) are rejected before invoking curl
  local bad_log="${dir}/curl-invalid-timeout.log"
  local bad_val err_out
  for bad_val in "" 0 00 07 -1 abc 1.5; do
    if err_out="$(
      STUB_ARCH=x86_64 \
      STUB_RELEASE_DIR="${dir}/release" \
      STUB_CURL_LOG="$bad_log" \
      CURL_CONNECT_TIMEOUT="$bad_val" \
      run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" v0.2.0 2>&1
    )"; then
      echo "expected invalid CURL_CONNECT_TIMEOUT=${bad_val} to fail" >&2
      return 1
    fi
    grep -q 'invalid CURL_CONNECT_TIMEOUT' <<< "$err_out"

    if err_out="$(
      STUB_ARCH=x86_64 \
      STUB_RELEASE_DIR="${dir}/release" \
      STUB_CURL_LOG="$bad_log" \
      CURL_MAX_TIME="$bad_val" \
      run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" v0.2.0 2>&1
    )"; then
      echo "expected invalid CURL_MAX_TIME=${bad_val} to fail" >&2
      return 1
    fi
    grep -q 'invalid CURL_MAX_TIME' <<< "$err_out"
  done

  # 4. CURL_CONNECT_TIMEOUT > CURL_MAX_TIME (including 64-bit arithmetic overflow values) is rejected before invoking curl
  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_CURL_LOG="$bad_log" \
    CURL_CONNECT_TIMEOUT=60 \
    CURL_MAX_TIME=10 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" v0.2.0 2>&1
  )"; then
    echo "expected CURL_CONNECT_TIMEOUT=60 CURL_MAX_TIME=10 to fail" >&2
    return 1
  fi
  grep -q 'CURL_CONNECT_TIMEOUT (60) must not exceed CURL_MAX_TIME (10)' <<< "$err_out"

  if err_out="$(
    STUB_ARCH=x86_64 \
    STUB_RELEASE_DIR="${dir}/release" \
    STUB_CURL_LOG="$bad_log" \
    CURL_CONNECT_TIMEOUT=18446744073709551617 \
    CURL_MAX_TIME=300 \
    run_ops "$dir" upgrade --bin "$bin" --env-file "$envf" v0.2.0 2>&1
  )"; then
    echo "expected 64-bit overflow CURL_CONNECT_TIMEOUT > CURL_MAX_TIME to fail" >&2
    return 1
  fi
  grep -q 'must not exceed CURL_MAX_TIME' <<< "$err_out"
  [[ ! -e "$bad_log" ]]

  # 5. Non-upgrade commands (--help, feature list, allow-list) are unaffected by invalid curl timeout env vars
  local non_upgrade_out
  non_upgrade_out="$(CURL_CONNECT_TIMEOUT="" CURL_MAX_TIME="07" "$OPS_SH" --help 2>&1)"
  grep -q 'CURL_CONNECT_TIMEOUT' <<< "$non_upgrade_out"

  non_upgrade_out="$(
    CURL_CONNECT_TIMEOUT="abc" \
    CURL_MAX_TIME="" \
    run_ops "$dir" feature list --env-file "$envf" --skip-caddy-check
  )"
  grep -q '^ENABLE_AUTH_PASSTHROUGH=' <<< "$non_upgrade_out"

  local caddy="${dir}/Caddyfile"
  cat > "$caddy" <<'EOF'
relay.example.com {
  @allowed remote_ip 198.51.100.10
}
EOF
  non_upgrade_out="$(
    CURL_CONNECT_TIMEOUT="0" \
    CURL_MAX_TIME="-1" \
    run_ops "$dir" allow-list --caddyfile "$caddy"
  )"
  grep -q '198\.51\.100\.10' <<< "$non_upgrade_out"
}

test_policy_list_defaults_and_values() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local envf="${dir}/gitrelay.env"

  # Missing env file -> (empty) without creating the file
  local out
  out="$(run_ops "$dir" policy list --env-file "$envf")"
  [[ ! -e "$envf" ]]
  grep -q '^ALLOWED_REPOS=(empty)$' <<< "$out"
  grep -q '^BLOCKED_REPOS=(empty)$' <<< "$out"

  # Configured values normalized and deduplicated without mutating file
  cat > "$envf" <<'EOF'
# comment
ALLOWED_REPOS=" My-Org/* , , GoLang/Go.git , my-org/* , dot-org/my.repo.GIT "
BLOCKED_REPOS=MY-ORG/Huge-Assets.git
EOF
  local before
  before="$(cat "$envf")"
  out="$(run_ops "$dir" policy list --env-file "$envf")"
  [[ "$(cat "$envf")" == "$before" ]]
  grep -q '^ALLOWED_REPOS=my-org/\*,golang/go,dot-org/my\.repo$' <<< "$out"
  grep -q '^BLOCKED_REPOS=my-org/huge-assets$' <<< "$out"

  # Malformed rule shown as invalid without mutating file
  cat > "$envf" <<'EOF'
ALLOWED_REPOS=*/*
BLOCKED_REPOS=
EOF
  out="$(run_ops "$dir" policy list --env-file "$envf")"
  grep -q '^ALLOWED_REPOS=\*/\* (invalid: \*/\*)$' <<< "$out"
  grep -q '^BLOCKED_REPOS=(empty)$' <<< "$out"
}

test_policy_allow_block_lifecycle_and_normalization() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local sc_log="${dir}/systemctl.log"
  local j_log="${dir}/journal.log"

  cat > "$envf" <<'EOF'
# keep this comment
LISTEN_ADDR=127.0.0.1:18080
MAX_CONCURRENT=16
EOF
  chmod 0640 "$envf"

  # 1. allow-add normalizes uppercase and strips optional .git suffix
  local out
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    STUB_JOURNAL_LOG="$j_log" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "My-Org/*"
  )"
  grep -q '\[OK\] startup log verified: repo_allowlist_enabled=true repo_blocklist_enabled=false' <<< "$out"
  grep -q '^added: my-org/\* to ALLOWED_REPOS ' <<< "$out"
  grep -q '^# keep this comment$' "$envf"
  grep -q '^MAX_CONCURRENT=16$' "$envf"
  grep -q '^ALLOWED_REPOS=my-org/\*$' "$envf"
  [[ "$(stat -c '%a' "$envf")" == "640" ]]
  grep -q -- '--since ' "$j_log"

  # 2. allow-add second rule with .GIT suffix
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "GoLang/Go.GIT"
  )"
  grep -q '^added: golang/go to ALLOWED_REPOS ' <<< "$out"
  grep -q '^ALLOWED_REPOS=my-org/\*,golang/go$' "$envf"

  # 3. block-add verifies both repo_allowlist_enabled=true and repo_blocklist_enabled=true
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy block-add --env-file "$envf" --bin "$bin" "MY-ORG/Huge-Assets.git"
  )"
  grep -q '\[OK\] startup log verified: repo_allowlist_enabled=true repo_blocklist_enabled=true' <<< "$out"
  grep -q '^added: my-org/huge-assets to BLOCKED_REPOS ' <<< "$out"
  grep -q '^BLOCKED_REPOS=my-org/huge-assets$' "$envf"

  # 4. allow-remove matches normalized case/.git and keeps remaining rule
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-remove --env-file "$envf" --bin "$bin" "GOLANG/go.git"
  )"
  grep -q '^removed: golang/go from ALLOWED_REPOS ' <<< "$out"
  grep -q '^ALLOWED_REPOS=my-org/\*$' "$envf"

  # 5. allow-remove last rule flips repo_allowlist_enabled to false
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-remove --env-file "$envf" --bin "$bin" "my-org/*"
  )"
  grep -q '\[OK\] startup log verified: repo_allowlist_enabled=false repo_blocklist_enabled=true' <<< "$out"
  grep -q '^removed: my-org/\* from ALLOWED_REPOS ' <<< "$out"
  grep -q '^ALLOWED_REPOS=$' "$envf"

  # 6. block-clear flips repo_blocklist_enabled to false
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy block-clear --env-file "$envf" --bin "$bin"
  )"
  grep -q '\[OK\] startup log verified: repo_allowlist_enabled=false repo_blocklist_enabled=false' <<< "$out"
  grep -q '^cleared: BLOCKED_REPOS ' <<< "$out"
  grep -q '^BLOCKED_REPOS=$' "$envf"

  # 7. allow-clear can recover from a malformed ALLOWED_REPOS entry
  printf 'LISTEN_ADDR=127.0.0.1:18080\nALLOWED_REPOS=*/*\n' > "$envf"
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-clear --env-file "$envf" --bin "$bin"
  )"
  grep -q '^cleared: ALLOWED_REPOS ' <<< "$out"
  grep -q '^ALLOWED_REPOS=$' "$envf"
}

test_policy_idempotent_noop() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local sc_log="${dir}/systemctl.log"

  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:18080
ALLOWED_REPOS=my-org/*,golang/go
EOF
  local before
  before="$(cat "$envf")"

  # Adding existing rule (different case / .git) is a no-op
  local out
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "GoLang/Go.git"
  )"
  grep -q '^unchanged: golang/go already in ALLOWED_REPOS ' <<< "$out"
  if [[ -e "$sc_log" ]] && grep -Eq '^(restart|reload) ' "$sc_log"; then
    echo "did not expect restart/reload on unchanged allow-add" >&2
    return 1
  fi
  [[ "$(cat "$envf")" == "$before" ]]

  # Removing absent rule is a no-op
  rm -f "$sc_log"
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-remove --env-file "$envf" --bin "$bin" "other/repo"
  )"
  grep -q '^unchanged: other/repo not in ALLOWED_REPOS ' <<< "$out"
  if [[ -e "$sc_log" ]] && grep -Eq '^(restart|reload) ' "$sc_log"; then
    echo "did not expect restart/reload on unchanged allow-remove" >&2
    return 1
  fi

  # Clearing already-empty BLOCKED_REPOS is a no-op
  rm -f "$sc_log"
  out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy block-clear --env-file "$envf" --bin "$bin"
  )"
  grep -q '^unchanged: BLOCKED_REPOS already empty ' <<< "$out"
  if [[ -e "$sc_log" ]] && grep -Eq '^(restart|reload) ' "$sc_log"; then
    echo "did not expect restart/reload on unchanged block-clear" >&2
    return 1
  fi
  [[ "$(cat "$envf")" == "$before" ]]
}

test_policy_validation_rejects_malformed_rules() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local sc_log="${dir}/systemctl.log"

  printf 'LISTEN_ADDR=127.0.0.1:18080\nALLOWED_REPOS=valid/repo\n' > "$envf"
  local before
  before="$(cat "$envf")"

  local owner40="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  local repo101="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  local bad_rules=(
    "*/*"
    "*/repo"
    "org-*/*"
    "org/app-*"
    "org/*-app"
    "org/repo*"
    "org"
    "org/"
    "/repo"
    "org/repo/extra"
    "https://github.com/org/repo"
    "-badorg/*"
    "-badorg/repo"
    "bad_owner/repo"
    "bad.owner/repo"
    "org/.git"
    "org/..git"
    "org/...git"
    "org/."
    "org/.."
    "org/repo.git.git"
    "org/*.git"
    "org/repo?foo=1"
    "org/repo#frag"
    "org /repo"
    "org/ repo"
    "valid/repo,other/repo"
    "${owner40}/repo"
    "org/${repo101}"
    "org/${repo101}.git"
    ""
    "   "
  )

  local rule err_out
  for rule in "${bad_rules[@]}"; do
    if err_out="$(
      STUB_ENV_FILE="$envf" \
      STUB_SYSTEMCTL_LOG="$sc_log" \
      run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" -- "$rule" 2>&1
    )"; then
      echo "expected malformed rule '${rule}' to fail" >&2
      return 1
    fi
    grep -q 'invalid repository rule' <<< "$err_out"
  done

  [[ ! -e "$sc_log" ]]
  [[ "$(cat "$envf")" == "$before" ]]

  # Boundary lengths (39-char owner, 100-char repo with .git) succeed
  local owner39="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  local repo100="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  local ok_out
  ok_out="$(
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy block-add --env-file "$envf" --bin "$bin" "${owner39}/${repo100}.git"
  )"
  grep -q "^added: ${owner39}/${repo100} to BLOCKED_REPOS " <<< "$ok_out"
}

test_policy_lock_no_caddy_and_flag_validation() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local flock_stub="${dir}/stubs/flock"
  local flock_log="${dir}/flock.log"
  local bad_caddy="${dir}/stubs/caddy-fail"

  make_stub_flock "$flock_stub"
  cat > "$bad_caddy" <<'EOF'
#!/usr/bin/env bash
echo "caddy must not be called by policy" >&2
exit 99
EOF
  chmod 0755 "$bad_caddy"

  printf 'LISTEN_ADDR=127.0.0.1:18080\n' > "$envf"

  # Succeeds under flock without ever invoking Caddy even if Caddyfile is missing
  local out
  out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_LOG="$flock_log" \
    CADDY_BIN="$bad_caddy" \
    CADDYFILE="${dir}/missing-Caddyfile" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "my-org/*"
  )"
  grep -q '^added: my-org/\* to ALLOWED_REPOS ' <<< "$out"
  grep -q '^-w 30 9$' "$flock_log"

  # Lock timeout fails cleanly without mutating env file
  local before
  before="$(cat "$envf")"
  local err_out
  if err_out="$(
    FLOCK_BIN="$flock_stub" \
    STUB_FLOCK_FAIL=1 \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy block-add --env-file "$envf" --bin "$bin" "bad-org/*" 2>&1
  )"; then
    echo "expected policy block-add to fail on flock timeout" >&2
    return 1
  fi
  grep -q 'timed out waiting for lock' <<< "$err_out"
  [[ "$(cat "$envf")" == "$before" ]]

  # Unsupported flags rejected on policy
  if err_out="$(run_ops "$dir" policy list --env-file "$envf" --skip-caddy-check 2>&1)"; then
    echo "expected --skip-caddy-check to be rejected on policy" >&2
    return 1
  fi
  grep -q -- '--skip-caddy-check is only valid with status or feature' <<< "$err_out"

  if err_out="$(run_ops "$dir" policy allow-clear --env-file "$envf" --restart 2>&1)"; then
    echo "expected --restart to be rejected on policy" >&2
    return 1
  fi
  grep -q -- '--restart is not valid with policy' <<< "$err_out"
}

test_policy_rollback_on_restart_healthcheck_and_log_mismatch() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"

  # 1. Existing env file rolled back on healthcheck failure
  printf 'LISTEN_ADDR=127.0.0.1:18080\nALLOWED_REPOS=existing/repo\n' > "$envf"
  local before
  before="$(cat "$envf")"
  local bad_bin="${dir}/bin/gitrelay-fail"
  make_stub_gitrelay "$bad_bin" "v0.2.0" "fail"
  local err_out
  if err_out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bad_bin" "new-org/*" 2>&1
  )"; then
    echo "expected policy allow-add to fail when healthcheck fails" >&2
    return 1
  fi
  grep -q 'policy change failed; rolling back' <<< "$err_out"
  [[ "$(cat "$envf")" == "$before" ]]
  [[ -z "$(find "$(dirname "$envf")" -maxdepth 1 \( -name 'gitrelay.env.tmp.*' -o -name 'gitrelay.env.bak.*' \))" ]]

  # 2. Existing env file rolled back on startup log policy mismatch
  local bad_journal="${dir}/bad-journal.log"
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:18080","repo_allowlist_enabled":true,"repo_blocklist_enabled":false}\n' > "$bad_journal"
  if err_out="$(
    STUB_JOURNAL_FILE="$bad_journal" \
    run_ops "$dir" policy block-add --env-file "$envf" --bin "$bin" "blocked-org/*" 2>&1
  )"; then
    echo "expected policy block-add to fail on startup log mismatch" >&2
    return 1
  fi
  grep -q 'startup log policy flags do not match expected state: repo_blocklist_enabled(expected=true)' <<< "$err_out"
  grep -q 'rolled back .* and gitrelay is healthy' <<< "$err_out"
  [[ "$(cat "$envf")" == "$before" ]]
  [[ -z "$(find "$(dirname "$envf")" -maxdepth 1 \( -name 'gitrelay.env.tmp.*' -o -name 'gitrelay.env.bak.*' \))" ]]

  # 3. Newly created env file is removed on rollback when restart fails
  local new_env="${dir}/created.env"
  if err_out="$(
    STUB_SYSTEMCTL_RESTART_FAIL=1 \
    run_ops "$dir" policy allow-add --env-file "$new_env" --bin "$bin" "new-org/*" 2>&1
  )"; then
    echo "expected policy allow-add to fail when systemctl restart fails" >&2
    return 1
  fi
  grep -q 'policy change failed; rolling back' <<< "$err_out"
  [[ ! -e "$new_env" ]]
  [[ -z "$(find "$(dirname "$new_env")" -maxdepth 1 \( -name 'created.env.tmp.*' -o -name 'created.env.bak.*' \))" ]]
}

test_status_reports_repo_policy_and_rejected_metric() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl-metrics"
  local metrics_file="${dir}/metrics.txt"

  cat > "$curl_stub" <<EOF
#!/usr/bin/env bash
cat "${metrics_file}"
EOF
  chmod 0755 "$curl_stub"

  cat > "$metrics_file" <<'EOF'
# TYPE gitrelay_requests_total counter
gitrelay_requests_total 42
# TYPE gitrelay_active_requests gauge
gitrelay_active_requests 1
# TYPE gitrelay_upstream_errors_total counter
gitrelay_upstream_errors_total 0
# TYPE gitrelay_rejected_repo_policy_total counter
gitrelay_rejected_repo_policy_total 7
# TYPE gitrelay_uptime_seconds gauge
gitrelay_uptime_seconds 120
EOF

  # 1. Configured valid allowlist and blocklist + rejected_repo_policy metric
  cat > "$envf" <<'EOF'
ALLOWED_REPOS=My-Org/*,GoLang/Go.git
BLOCKED_REPOS=My-Org/Huge.git
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] repo_policy: allow=my-org/\*,golang/go block=my-org/huge mode=allowlist-with-blocklist$' <<< "$out"
  grep -q '\[OK\] metrics (http://127\.0\.0\.1:8080/metrics): requests=42 active=1 upstream_errors=0 uptime_s=120 rejected_repo_policy=7' <<< "$out"

  # 2. Empty policy
  printf 'LISTEN_ADDR=127.0.0.1:8080\n' > "$envf"
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] repo_policy: allow=(empty) block=(empty) mode=unrestricted$' <<< "$out"

  # 3. Malformed policy emits [WARN]
  printf 'ALLOWED_REPOS=*/*\nBLOCKED_REPOS=good/repo\n' > "$envf"
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[WARN\] repo_policy: allow=invalid block=good/repo mode=invalid (invalid rule in ALLOWED_REPOS: \*/\*)$' <<< "$out"
}

test_policy_shadowing_warnings_list_modify_and_status() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  # 1. Valid org-minus-repo exception: allowlist-with-blocklist, zero warnings across list & status
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ALLOWED_REPOS=my-org/*
BLOCKED_REPOS=my-org/secret
EOF
  local out
  out="$(run_ops "$dir" policy list --env-file "$envf")"
  grep -q '^REPO_POLICY_MODE=allowlist-with-blocklist$' <<< "$out"
  if grep -q '^warning:' <<< "$out"; then
    echo "unexpected shadowing warning for valid org-minus-repo exception: ${out}" >&2
    return 1
  fi

  out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] repo_policy: allow=my-org/\* block=my-org/secret mode=allowlist-with-blocklist$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # 2. allow-add shadowed by existing owner wildcard in BLOCKED_REPOS -> non-blocking warning + deny-all
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
BLOCKED_REPOS=my-org/*
EOF
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "my-org/app"
  )"
  grep -q '^added: my-org/app to ALLOWED_REPOS ' <<< "$out"
  grep -q '^warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/\*$' <<< "$out"
  grep -q '^warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories$' <<< "$out"

  # policy list reports deny-all and shadowing warnings
  out="$(run_ops "$dir" policy list --env-file "$envf")"
  grep -q '^REPO_POLICY_MODE=deny-all$' <<< "$out"
  grep -q '^warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/\*$' <<< "$out"
  grep -q '^warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories$' <<< "$out"

  # status reports [WARN] repo_policy and increments warn_count
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[WARN\] repo_policy: allow=my-org/app block=my-org/\* mode=deny-all (ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/\*; all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories)$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 3. Adding a reachable allow rule transitions from deny-all to allowlist-with-blocklist (partial shadowing)
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "other/repo"
  )"
  grep -q '^added: other/repo to ALLOWED_REPOS ' <<< "$out"
  grep -q '^warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/\*$' <<< "$out"
  if grep -q 'relay denies all repositories' <<< "$out"; then
    echo "unexpected deny-all warning when reachable allow rule exists: ${out}" >&2
    return 1
  fi

  # 4. allow-remove of the only reachable rule re-triggers deny-all lockout warning
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-remove --env-file "$envf" --bin "$bin" "other/repo"
  )"
  grep -q '^removed: other/repo from ALLOWED_REPOS ' <<< "$out"
  grep -q '^warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/\*$' <<< "$out"
  grep -q '^warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories$' <<< "$out"

  # 5. block-clear removes shadowing warnings cleanly
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy block-clear --env-file "$envf" --bin "$bin"
  )"
  grep -q '^cleared: BLOCKED_REPOS ' <<< "$out"
  if grep -q '^warning:' <<< "$out"; then
    echo "unexpected warning after block-clear: ${out}" >&2
    return 1
  fi

  # 6. Exact repo overlap via block-add warns and reports deny-all
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy block-add --env-file "$envf" --bin "$bin" "my-org/app"
  )"
  grep -q '^added: my-org/app to BLOCKED_REPOS ' <<< "$out"
  grep -q '^warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/app$' <<< "$out"
  grep -q '^warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories$' <<< "$out"

  # 7. block-remove removes exact overlap warning cleanly
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy block-remove --env-file "$envf" --bin "$bin" "my-org/app"
  )"
  grep -q '^removed: my-org/app from BLOCKED_REPOS ' <<< "$out"
  if grep -q '^warning:' <<< "$out"; then
    echo "unexpected warning after block-remove: ${out}" >&2
    return 1
  fi

  # 8. allow-clear produces no warnings
  out="$(
    STUB_ENV_FILE="$envf" \
    run_ops "$dir" policy allow-clear --env-file "$envf" --bin "$bin"
  )"
  grep -q '^cleared: ALLOWED_REPOS ' <<< "$out"
  if grep -q '^warning:' <<< "$out"; then
    echo "unexpected warning after allow-clear: ${out}" >&2
    return 1
  fi
}

test_status_metrics_bypasses_proxy_env() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local args_log="${dir}/curl_args.log"
  make_stub_curl_metrics "$curl_stub" 12 0 0 120

  local listen_addr out
  for listen_addr in "127.0.0.1:8080" "[::1]:8080"; do
    printf 'LISTEN_ADDR=%s\n' "$listen_addr" > "$envf"
    : > "$args_log"
    out="$(
      HTTP_PROXY="http://127.0.0.1:9" \
      http_proxy="http://127.0.0.1:9" \
      ALL_PROXY="http://127.0.0.1:9" \
      STUB_CURL_ARGS_LOG="$args_log" \
      CURL_BIN="$curl_stub" \
      STUB_ENV_FILE="$envf" \
      run_ops "$dir" status --skip-caddy-check --bin "$bin" --env-file "$envf"
    )"
    grep -Fq "[OK] metrics (http://${listen_addr}/metrics): requests=12 active=0 upstream_errors=0 uptime_s=120" <<< "$out"
    grep -q '^Summary: failures=0, warnings=0$' <<< "$out"
    grep -Fq -- "--noproxy * http://${listen_addr}/metrics" "$args_log"
  done
}

test_status_runtime_drift_matching_and_feature_drift() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  # 1. Latest startup log matches disk flags (even when an older startup line differed)
  cat > "$envf" <<'EOF'
ENABLE_AUTH_PASSTHROUGH=true
ENABLE_PUSH=true
ENABLE_LANDING_PAGE=false
EOF
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
{"level":"INFO","msg":"service started","auth_passthrough":true,"push_enabled":true,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":false,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=(empty) block=(empty) mode=unrestricted$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # 2. Disk feature edits not yet applied to running daemon emit [WARN] with restart hint
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":true,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] features: ' <<< "$out"
  grep -Fq 'runtime drift: push_enabled(disk=true, running=false), landing_page_enabled(disk=false, running=true); run systemctl restart gitrelay' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=(empty) block=(empty) mode=unrestricted$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 3. Invalid feature boolean is skipped for drift while valid drifted flag is still reported
  cat > "$envf" <<'EOF'
ENABLE_AUTH_PASSTHROUGH=true
ENABLE_PUSH=true
ENABLE_LANDING_PAGE=notabool
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq 'invalid boolean for ENABLE_LANDING_PAGE; runtime drift: push_enabled(disk=true, running=false); run systemctl restart gitrelay' <<< "$out"
  if grep -Fq 'landing_page_enabled(' <<< "$out"; then
    echo "did not expect invalid landing_page flag in drift list" >&2
    return 1
  fi
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"
}

test_status_runtime_drift_policy_enable_and_disable() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  # 1. Policy enabled on disk while running daemon has allowlist disabled
  cat > "$envf" <<'EOF'
ALLOWED_REPOS=my-org/*
EOF
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -Fq '[WARN] repo_policy: allow=my-org/* block=(empty) mode=allowlist-only (runtime drift: repo_allowlist_enabled(disk=true, running=false); run systemctl restart gitrelay)' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 2. Policy cleared on disk while running daemon still has allowlist and blocklist enabled
  printf 'LISTEN_ADDR=127.0.0.1:8080\n' > "$envf"
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":true,"repo_blocklist_enabled":true}
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] repo_policy: allow=(empty) block=(empty) mode=unrestricted (runtime drift: repo_allowlist_enabled(disk=false, running=true), repo_blocklist_enabled(disk=false, running=true); run systemctl restart gitrelay)' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 3. Malformed ALLOWED_REPOS is skipped for drift while valid BLOCKED_REPOS drift is still reported
  cat > "$envf" <<'EOF'
ALLOWED_REPOS=*/*
BLOCKED_REPOS=good/repo
EOF
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] repo_policy: allow=invalid block=good/repo mode=invalid (invalid rule in ALLOWED_REPOS: */*; runtime drift: repo_blocklist_enabled(disk=true, running=false); run systemctl restart gitrelay)' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"
}

test_status_runtime_drift_absent_logs_and_inactive_unit() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  cat > "$envf" <<'EOF'
ENABLE_RELEASE_DOWNLOAD=true
ALLOWED_REPOS=my-org/*
EOF

  # 1. Journal has no "service started" entry on active unit -> [WARN] runtime drift unavailable
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"request completed","status":200}
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] runtime drift: unable to verify against active startup log (no "service started" entry found in journalctl)' <<< "$out"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=my-org/\* block=(empty) mode=allowlist-only$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 2. journalctl failure on active unit -> [WARN] runtime drift unavailable + journalctl read failure
  local fail_jctl="${dir}/stubs/journalctl-fail"
  cat > "$fail_jctl" <<'EOF'
#!/usr/bin/env bash
exit 1
EOF
  chmod 0755 "$fail_jctl"
  out="$(
    CURL_BIN="$curl_stub" \
    JOURNALCTL_BIN="$fail_jctl" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] runtime drift: unable to verify against active startup log (no "service started" entry found in journalctl)' <<< "$out"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=my-org/\* block=(empty) mode=allowlist-only$' <<< "$out"
  grep -q '^\[WARN\] failed to read journalctl for gitrelay$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=2$' <<< "$out"

  # 3. gitrelay systemd unit inactive -> drift check skipped even when startup log mismatches
  local inactive_sc="${dir}/stubs/systemctl-inactive"
  cat > "$inactive_sc" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "is-active" ]]; then
  echo "inactive"
  exit 3
fi
exit 0
EOF
  chmod 0755 "$inactive_sc"
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}
EOF
  if out="$(
    CURL_BIN="$curl_stub" \
    SYSTEMCTL_BIN="$inactive_sc" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"; then
    echo "expected status to fail when gitrelay is inactive" >&2
    return 1
  fi
  grep -q '^\[FAIL\] systemd gitrelay: inactive$' <<< "$out"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=my-org/\* block=(empty) mode=allowlist-only$' <<< "$out"
  grep -q '^Summary: failures=1, warnings=0$' <<< "$out"
}

test_status_runtime_drift_older_binary_compatibility() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal_old.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  # Older binary omits raw_download_enabled, landing_page_enabled, repo_allowlist_enabled, repo_blocklist_enabled
  cat > "$jfile" <<'EOF'
{"level":"INFO","msg":"service started","auth_passthrough":false,"push_enabled":false,"release_download_enabled":true,"archive_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false}
EOF

  # 1. Disk values at defaults for omitted keys -> no false warning
  cat > "$envf" <<'EOF'
ENABLE_RELEASE_DOWNLOAD=true
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] features: ' <<< "$out"
  grep -q '^\[OK\] repo_policy: allow=(empty) block=(empty) mode=unrestricted$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # 2. Disk values differ from defaults for omitted keys -> [WARN] with running=absent
  cat > "$envf" <<'EOF'
ENABLE_RELEASE_DOWNLOAD=true
ENABLE_RAW_DOWNLOAD=true
ENABLE_LANDING_PAGE=false
ALLOWED_REPOS=my-org/*
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] features: ' <<< "$out"
  grep -Fq 'runtime drift: raw_download_enabled(disk=true, running=absent), landing_page_enabled(disk=false, running=absent); run systemctl restart gitrelay' <<< "$out"
  grep -Fq '[WARN] repo_policy: allow=my-org/* block=(empty) mode=allowlist-only (runtime drift: repo_allowlist_enabled(disk=true, running=absent); run systemctl restart gitrelay)' <<< "$out"
  grep -q '^Summary: failures=0, warnings=2$' <<< "$out"
}

test_status_runtime_drift_invocation_id_and_timestamp_beyond_500_lines() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal_busy.log"
  local j_log="${dir}/journal_args.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_RELEASE_DOWNLOAD=true
EOF

  # Build a journal with 1 startup line (release_download_enabled=false) followed by 3000 request lines
  # (>180 KiB so journalctl receives SIGPIPE/141 when awk exits early on the first matching line).
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","auth_passthrough":false,"push_enabled":false,"git_push_max_bytes":134217728,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false}\n' > "$jfile"
  awk 'BEGIN { for (i = 1; i <= 3000; i++) printf "{\"level\":\"INFO\",\"msg\":\"request\",\"status\":200,\"seq\":%d}\n", i }' >> "$jfile"

  # Custom journalctl stub that honors -n N (simulating real journald tail truncation)
  # while returning the full invocation log when _SYSTEMD_INVOCATION_ID= or --since is passed without -n.
  local jctl_stub="${dir}/stubs/journalctl_windowed"
  cat > "$jctl_stub" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${STUB_JOURNAL_LOG:-}" ]]; then
  echo "$*" >> "$STUB_JOURNAL_LOG"
fi
n_val=""
while (( $# > 0 )); do
  case "$1" in
    -n)
      n_val="${2:-}"
      shift 2
      ;;
    *)
      shift
      ;;
  esac
done
if [[ -n "$n_val" ]]; then
  tail -n "$n_val" "$STUB_JOURNAL_FILE"
else
  cat "$STUB_JOURNAL_FILE"
fi
EOF
  chmod 0755 "$jctl_stub"

  # 1. With InvocationID available, ops.sh streams _SYSTEMD_INVOCATION_ID into awk, handles SIGPIPE (141)
  # without falling back to --since or -n, and detects drift past 3000 lines
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    JOURNALCTL_BIN="$jctl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    STUB_JOURNAL_LOG="$j_log" \
    STUB_SYSTEMCTL_INVOCATION_ID="0123456789abcdef0123456789abcdef" \
    STUB_SYSTEMCTL_ACTIVE_ENTER_TS="Thu 2026-01-01 00:00:00 UTC" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '_SYSTEMD_INVOCATION_ID=0123456789abcdef0123456789abcdef' "$j_log"
  if grep -Fq -- '--since' "$j_log"; then
    echo "did not expect --since fallback after _SYSTEMD_INVOCATION_ID match" >&2
    return 1
  fi
  grep -Fq '[WARN] features: ' <<< "$out"
  grep -Fq 'runtime drift: release_download_enabled(disk=true, running=false); run systemctl restart gitrelay' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 2. Without InvocationID, ops.sh falls back to ActiveEnterTimestamp (--since) and still detects drift past 600 lines
  : > "$j_log"
  out="$(
    CURL_BIN="$curl_stub" \
    JOURNALCTL_BIN="$jctl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    STUB_JOURNAL_LOG="$j_log" \
    STUB_SYSTEMCTL_ACTIVE_ENTER_TS="Thu 2026-01-01 00:00:00 UTC" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq -- '--since Thu 2026-01-01 00:00:00 UTC' "$j_log"
  grep -Fq 'runtime drift: release_download_enabled(disk=true, running=false); run systemctl restart gitrelay' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"
}

test_status_runtime_drift_policy_digests_and_canonical_equivalence() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal_digest.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  local allow_sha block_sha
  allow_sha="$(printf '%s' 'golang/go,my-org/*' | sha256sum | awk '{print tolower($1)}')"
  block_sha="$(printf '%s' 'my-org/secret' | sha256sum | awk '{print tolower($1)}')"

  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","auth_passthrough":false,"push_enabled":false,"git_push_max_bytes":134217728,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":true,"repo_blocklist_enabled":true,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$allow_sha" "$block_sha" > "$jfile"

  # 1. Reordered, mixed-case, whitespace, .git suffix, and duplicate rules match canonical digest -> [OK]
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ALLOWED_REPOS= MY-ORG/* , GoLang/Go.git , my-org/*
BLOCKED_REPOS= My-Org/Secret.GIT
EOF
  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -q '^\[OK\] repo_policy: allow=my-org/\*,golang/go block=my-org/secret mode=allowlist-with-blocklist$' <<< "$out"
  grep -q '^Summary: failures=0, warnings=0$' <<< "$out"

  # 2. Replacing a rule inside non-empty ALLOWED_REPOS triggers digest drift [WARN]
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ALLOWED_REPOS=my-org/*,golang/tools
BLOCKED_REPOS=my-org/secret
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] repo_policy: allow=my-org/*,golang/tools block=my-org/secret mode=allowlist-with-blocklist (runtime drift: repo_allowlist_sha256(' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 3. Adding a rule to non-empty BLOCKED_REPOS triggers blocklist digest drift [WARN]
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ALLOWED_REPOS=my-org/*,golang/go
BLOCKED_REPOS=my-org/secret,other/bad
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq 'runtime drift: repo_blocklist_sha256(' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"

  # 4. If compute_repo_policy_sha256 fails while digests are present in startup log,
  # drift check falls back to repo_allowlist_enabled / repo_blocklist_enabled booleans
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
EOF
  out="$(
    CURL_BIN="$curl_stub" \
    SHA256SUM_BIN=/bin/false \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] repo_policy: allow=(empty) block=(empty) mode=unrestricted (runtime drift: repo_allowlist_enabled(disk=false, running=true), repo_blocklist_enabled(disk=false, running=true); run systemctl restart gitrelay)' <<< "$out"
  grep -q '^Summary: failures=0, warnings=1$' <<< "$out"
}

test_status_runtime_drift_listen_addr_and_push_max_bytes() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local curl_stub="${dir}/stubs/curl_metrics"
  local jfile="${dir}/journal_listen.log"
  make_stub_curl_metrics "$curl_stub" 10 0 0 60

  local empty_sha
  empty_sha="$(printf '' | sha256sum | awk '{print tolower($1)}')"

  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:18080
ENABLE_AUTH_PASSTHROUGH=true
ENABLE_PUSH=true
GIT_PUSH_MAX_BYTES=67108864
EOF
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","auth_passthrough":true,"push_enabled":true,"git_push_max_bytes":134217728,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$empty_sha" "$empty_sha" > "$jfile"

  local out
  out="$(
    CURL_BIN="$curl_stub" \
    STUB_JOURNAL_FILE="$jfile" \
    run_ops "$dir" status --skip-caddy-check --env-file "$envf" --bin "$bin"
  )"
  grep -Fq '[WARN] features: ' <<< "$out"
  grep -Fq 'runtime drift: git_push_max_bytes(disk=67108864, running=134217728); run systemctl restart gitrelay' <<< "$out"
  grep -Fq '[WARN] listen: runtime drift: listen(disk=127.0.0.1:18080, running=127.0.0.1:8080); run systemctl restart gitrelay' <<< "$out"
  grep -q '^Summary: failures=0, warnings=2$' <<< "$out"
}

test_feature_and_policy_reconcile_live_runtime_drift() {
  local dir="$1"
  setup_stub_env "$dir" "v0.2.0" "pass"
  local bin="${dir}/bin/gitrelay"
  local envf="${dir}/gitrelay.env"
  local sc_log="${dir}/systemctl.log"
  local restarted_flag="${dir}/restarted.flag"

  # Custom systemctl stub that creates restarted_flag on restart
  local sc_stub="${dir}/stubs/systemctl_reconcile"
  cat > "$sc_stub" <<EOF
#!/usr/bin/env bash
if [[ -n "\${STUB_SYSTEMCTL_LOG:-}" ]]; then
  echo "\$*" >> "\$STUB_SYSTEMCTL_LOG"
fi
case "\${1:-}" in
  restart)
    : > "${restarted_flag}"
    exit 0
    ;;
  is-active)
    if [[ "\${2:-}" != "--quiet" ]]; then
      echo "active"
    fi
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
  chmod 0755 "$sc_stub"

  # Custom journalctl stub: before restart returns stale startup log, after restart delegates to default stub
  local jctl_stub="${dir}/stubs/journalctl_reconcile"
  cat > "$jctl_stub" <<EOF
#!/usr/bin/env bash
if [[ -f "${restarted_flag}" ]]; then
  exec "${dir}/stubs/journalctl" "\$@"
fi
cat "\$STUB_STALE_JOURNAL_FILE"
EOF
  chmod 0755 "$jctl_stub"

  local stale_j="${dir}/stale.log"
  local empty_sha
  empty_sha="$(printf '' | sha256sum | awk '{print tolower($1)}')"

  # 1. feature enable reconciles drifted live process when disk already has ENABLE_RELEASE_DOWNLOAD=true
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ENABLE_RELEASE_DOWNLOAD=true
EOF
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","auth_passthrough":false,"push_enabled":false,"git_push_max_bytes":134217728,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":false,"repo_blocklist_enabled":false,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$empty_sha" "$empty_sha" > "$stale_j"
  rm -f "$restarted_flag" "$sc_log"

  local out
  out="$(
    SYSTEMCTL_BIN="$sc_stub" \
    JOURNALCTL_BIN="$jctl_stub" \
    STUB_STALE_JOURNAL_FILE="$stale_j" \
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" feature enable --env-file "$envf" --bin "$bin" release-download
  )"
  grep -q '^reconciled: release-download ' <<< "$out"
  grep -q '^\[OK\] startup log verified:' <<< "$out"
  grep -q '^restart gitrelay$' "$sc_log"

  # 2. policy allow-add reconciles drifted live process when disk already contains the rule
  local old_allow_sha
  old_allow_sha="$(printf '%s' 'other-org/*' | sha256sum | awk '{print tolower($1)}')"
  cat > "$envf" <<'EOF'
LISTEN_ADDR=127.0.0.1:8080
ALLOWED_REPOS=my-org/*
EOF
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","auth_passthrough":false,"push_enabled":false,"git_push_max_bytes":134217728,"release_download_enabled":false,"archive_download_enabled":false,"raw_download_enabled":false,"lfs_enabled":false,"release_metadata_enabled":false,"landing_page_enabled":true,"repo_allowlist_enabled":true,"repo_blocklist_enabled":false,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$old_allow_sha" "$empty_sha" > "$stale_j"
  rm -f "$restarted_flag" "$sc_log"

  out="$(
    SYSTEMCTL_BIN="$sc_stub" \
    JOURNALCTL_BIN="$jctl_stub" \
    STUB_STALE_JOURNAL_FILE="$stale_j" \
    STUB_ENV_FILE="$envf" \
    STUB_SYSTEMCTL_LOG="$sc_log" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "my-org/*"
  )"
  grep -q '^reconciled: ALLOWED_REPOS ' <<< "$out"
  grep -q '^\[OK\] startup log verified: repo_allowlist_enabled=true repo_blocklist_enabled=false$' <<< "$out"
  grep -q '^restart gitrelay$' "$sc_log"

  # 3. policy modify rolls back when startup log has matching boolean but mismatched digest
  local bad_digest_j="${dir}/bad_digest.log"
  printf '{"level":"INFO","msg":"service started","listen":"127.0.0.1:8080","repo_allowlist_enabled":true,"repo_blocklist_enabled":false,"repo_allowlist_sha256":"%s","repo_blocklist_sha256":"%s"}\n' \
    "$old_allow_sha" "$empty_sha" > "$bad_digest_j"
  local err_out=""
  if err_out="$(
    STUB_JOURNAL_FILE="$bad_digest_j" \
    run_ops "$dir" policy allow-add --env-file "$envf" --bin "$bin" "golang/go" 2>&1
  )"; then
    echo "expected policy allow-add to fail on startup log digest mismatch" >&2
    return 1
  fi
  grep -Fq 'repo_allowlist_sha256(expected=' <<< "$err_out"
  grep -q '^ALLOWED_REPOS=my-org/\*$' "$envf"
}

run_test "runner enforces errexit in test subshells" test_runner_enforces_errexit_in_subshell
run_test "help documents new commands and flags" test_help_output
run_test "upgrade succeeds on x86_64/amd64 with backup and atomic swap" test_upgrade_success_amd64
run_test "upgrade succeeds on aarch64/arm64" test_upgrade_success_arm64
run_test "upgrade rejects unsupported architecture" test_upgrade_unsupported_arch
run_test "upgrade rejects SHA256SUMS checksum mismatch" test_upgrade_checksum_mismatch
run_test "upgrade auto-rolls back on healthcheck failure" test_upgrade_auto_rollback_on_healthcheck_fail
run_test "upgrade respects --no-rollback on healthcheck failure" test_upgrade_no_rollback_flag
run_test "rollback recovers backup binary and rejects missing backup" test_rollback_recovery_and_missing_backup
run_test "feature list prints defaults and configured values" test_feature_list_defaults_and_values
run_test "feature enable/disable preserves env keys, comments, and permissions" test_feature_enable_disable_preserves_env_and_perms
run_test "feature push enforces auth-passthrough dependency and max-bytes bounds" test_feature_push_auth_dependency_and_max_bytes
run_test "feature enable validates Caddy log redaction and supports --skip-caddy-check" test_feature_caddy_log_redaction_checks
run_test "feature commands handle empty GIT_PUSH_MAX_BYTES without field shifting and pass --since to journalctl" test_feature_empty_push_max_bytes_no_field_shift
run_test "feature enable rolls back env file on restart or healthcheck failure" test_feature_rollback_env_file_on_failure
run_test "feature enable detects startup log flag mismatch" test_feature_startup_log_mismatch_detected
run_test "feature lfs enables/disables independently and rolls back on failure" test_feature_lfs_enable_disable_and_rollback
run_test "feature enable lfs detects lfs_enabled startup log mismatch" test_feature_lfs_startup_log_mismatch_detected
run_test "status reports lfs feature state and lfs metrics counters" test_status_reports_lfs_feature_and_metrics
run_test "feature release-metadata enables/disables independently and rolls back on failure" test_feature_release_metadata_enable_disable_and_rollback
run_test "feature enable release-metadata detects release_metadata_enabled startup log mismatch" test_feature_release_metadata_startup_log_mismatch_detected
run_test "status reports release-metadata feature state and metrics counter" test_status_reports_release_metadata_feature_and_metrics
run_test "feature raw-download enables/disables independently and rolls back on failure" test_feature_raw_download_enable_disable_and_rollback
run_test "feature enable raw-download detects raw_download_enabled startup log mismatch" test_feature_raw_download_startup_log_mismatch_detected
run_test "status reports raw-download feature state and raw_downloads metrics counter" test_status_reports_raw_download_feature_and_metrics
run_test "feature landing-page handles default-true lifecycle, rollback, and status warnings" test_feature_landing_page_default_true_lifecycle_and_rollback
run_test "startup log verification tolerates absent newer default flags on older binaries" test_feature_startup_log_older_binary_compatibility
run_test "existing allow-list command continues to work" test_existing_allow_list_regression
run_test "allow-add/remove honors FLOCK_BIN and handles lock timeout" test_allow_modify_honors_flock_bin
run_test "feature env update handles spaced assignments and CRLF lines via AWK_ENV_HELPERS" test_feature_env_update_handles_spaced_assignments_and_crlf
run_test "env parser handles spaced assignments, quotes, escapes, and leading UTF-8 BOM" test_env_parser_spaced_assignments_quotes_escapes_and_bom
run_test "env parser ignores export prefix and emits warnings without leaking raw values" test_env_parser_warns_and_ignores_export_prefix_without_leaking_values
run_test "env parser flags malformed quotes and warns without leaking raw values" test_env_parser_malformed_quotes_warn_without_leaking_values
run_test "resolve_listen_addr fails closed on malformed quotes and explicit empty LISTEN_ADDR" test_resolve_listen_addr_rejects_malformed_quotes_and_explicit_empty
run_test "version helper strips CR/extra lines and rollback preserves restart error message" test_version_and_rollback_restart_errors
run_test "upgrade and rollback honor FLOCK_BIN and handle lock timeout" test_upgrade_and_rollback_lock_timeout
run_test "upgrade skips backup overwrite and restart when already at target version" test_upgrade_same_version_idempotent_preserves_backup
run_test "feature enable/disable is idempotent on no-op and still updates push-max-bytes" test_feature_idempotent_noop_and_push_max_bytes_update
run_test "allow-add/remove rolls back Caddyfile on reload, restart, or is-active failure" test_allow_modify_caddy_reload_and_is_active_rollback
run_test "status --skip-caddy-check succeeds without Caddy while default status still checks Caddy" test_status_skip_caddy_check
run_test "--skip-caddy-check is rejected on unsupported subcommands and accepted on feature subcommands" test_skip_caddy_check_rejected_on_unsupported_subcommands
run_test "SKIP_CADDY_CHECK env override works on status/feature, validates input, and keeps upgrade/allow-list compatible" test_skip_caddy_check_env_override_and_validation
run_test "status emits hint on :443 warning and omits hint when Caddy checks pass" test_status_hint_on_443_warning_only_and_silent_when_caddy_ok
run_test "upgrade --with-ops updates binary and ops.sh with backup and OPS_SCRIPT_PATH override" test_upgrade_with_ops_success_and_env_override
run_test "upgrade --with-ops --templates-dir stages deploy templates and blocks protected /etc paths" test_upgrade_with_ops_templates_dir_and_etc_guard
run_test "upgrade --with-ops rejects gitrelay-ops.tar.gz checksum mismatch without mutating ops.sh" test_upgrade_with_ops_checksum_mismatch_rejected
run_test "upgrade --with-ops rejects bash -n syntax failure without mutating ops.sh" test_upgrade_with_ops_bash_syntax_failure_preserves_script
run_test "upgrade --with-ops rejects archive path traversal entries before extraction" test_upgrade_with_ops_rejects_path_traversal
run_test "upgrade --with-ops skips ops.sh update when binary upgrade fails" test_upgrade_with_ops_skips_ops_on_binary_failure
run_test "default binary-only upgrade skips ops bundle download and prints --with-ops hint" test_upgrade_default_binary_only_and_hint
run_test "upgrade --with-ops flags are validated on upgrade and rejected on other subcommands" test_upgrade_with_ops_flag_validation
run_test "status surfaces collapsed healthcheck stderr and preserves empty-stderr fallback" test_status_surfaces_healthcheck_stderr
run_test "wait_for_gitrelay_healthy surfaces stderr and bounded journalctl tail on exhaustion" test_wait_healthy_exhaustion_stderr_and_journal_tail
run_test "wait_for_gitrelay_healthy breaks early on systemd failed state" test_wait_healthy_breaks_early_on_failed_state
run_test "wait_for_gitrelay_healthy continues polling on systemd activating state" test_wait_healthy_continues_polling_on_activating_state
run_test "upgrade latest resolves /releases/latest/download and preserves --base-url and explicit tags" test_upgrade_latest_alias_and_base_url
run_test "upgrade applies default and custom curl timeouts and rejects invalid values before curl" test_upgrade_curl_timeouts_default_custom_and_validation
run_test "status passes --noproxy '*' on loopback metrics curl probes with proxy env vars set" test_status_metrics_bypasses_proxy_env
run_test "policy list prints empty defaults, normalized values, and invalid markers without mutating env" test_policy_list_defaults_and_values
run_test "policy allow/block add, remove, clear lifecycle normalizes rules and verifies startup logs" test_policy_allow_block_lifecycle_and_normalization
run_test "policy add/remove/clear are idempotent no-ops when state is unchanged" test_policy_idempotent_noop
run_test "policy rejects malformed repository rules before touching env file or restarting" test_policy_validation_rejects_malformed_rules
run_test "policy honors FLOCK_BIN, skips Caddy checks, and rejects unsupported flags" test_policy_lock_no_caddy_and_flag_validation
run_test "policy rolls back env file on restart, healthcheck, or startup log mismatch" test_policy_rollback_on_restart_healthcheck_and_log_mismatch
run_test "status reports repo_policy state/warnings and rejected_repo_policy metric" test_status_reports_repo_policy_and_rejected_metric
run_test "status detects runtime feature drift against startup logs and stays OK when matching" test_status_runtime_drift_matching_and_feature_drift
run_test "status detects runtime repo_policy enable and disable drift against startup logs" test_status_runtime_drift_policy_enable_and_disable
run_test "status skips runtime drift warnings when gitrelay is inactive and warns when active startup log is absent" test_status_runtime_drift_absent_logs_and_inactive_unit
run_test "status runtime drift tolerates absent default flags on older binaries and warns on non-default disk values" test_status_runtime_drift_older_binary_compatibility
run_test "status detects runtime drift beyond 500 lines via InvocationID and ActiveEnterTimestamp fallback" test_status_runtime_drift_invocation_id_and_timestamp_beyond_500_lines
run_test "status detects policy rule drift via canonical SHA-256 digests and ignores order/case/whitespace" test_status_runtime_drift_policy_digests_and_canonical_equivalence
run_test "status detects LISTEN_ADDR and GIT_PUSH_MAX_BYTES runtime drift" test_status_runtime_drift_listen_addr_and_push_max_bytes
run_test "feature and policy commands reconcile live runtime drift and verify policy digests" test_feature_and_policy_reconcile_live_runtime_drift
run_test "policy list, modify, and status report deterministic shadowing and deny-all warnings" test_policy_shadowing_warnings_list_modify_and_status

finish_tests
