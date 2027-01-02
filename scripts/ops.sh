#!/usr/bin/env bash
set -euo pipefail

# Declarative feature registry:
#   cli_name|env_key|default_val|status_key|log_key|caddy_profile|help_text
readonly -a FEATURE_REGISTRY=(
  "auth-passthrough|ENABLE_AUTH_PASSTHROUGH|false|auth_passthrough|auth_passthrough|auth|private repo credential passthrough"
  "push|ENABLE_PUSH|false|push|push_enabled|auth|git-receive-pack; requires auth-passthrough"
  "release-download|ENABLE_RELEASE_DOWNLOAD|false|release_download|release_download_enabled|none|public Release asset streaming"
  "archive-download|ENABLE_ARCHIVE_DOWNLOAD|false|archive_download|archive_download_enabled|none|public Archive streaming"
  "raw-download|ENABLE_RAW_DOWNLOAD|false|raw_download|raw_download_enabled|none|public Raw file streaming"
  "lfs|ENABLE_LFS|false|lfs|lfs_enabled|lfs|read-only Git LFS batch rewrite and object streaming"
  "release-metadata|ENABLE_RELEASE_METADATA|false|release_metadata|release_metadata_enabled|none|public GitHub Release/Tag metadata API"
  "landing-page|ENABLE_LANDING_PAGE|true|landing_page|landing_page_enabled|none|GET / plain-text usage landing page (default: true)"
)

FEATURE_CLI_NAMES=()
FEATURE_ENV_KEYS=()
FEATURE_DEFAULTS=()
FEATURE_STATUS_KEYS=()
FEATURE_LOG_KEYS=()
FEATURE_CADDY_PROFILES=()
FEATURE_HELP_TEXTS=()

init_feature_registry() {
  local entry cli env_key def_val status_key log_key caddy_prof help_txt
  for entry in "${FEATURE_REGISTRY[@]}"; do
    IFS='|' read -r cli env_key def_val status_key log_key caddy_prof help_txt <<< "$entry"
    FEATURE_CLI_NAMES+=("$cli")
    FEATURE_ENV_KEYS+=("$env_key")
    FEATURE_DEFAULTS+=("$def_val")
    FEATURE_STATUS_KEYS+=("$status_key")
    FEATURE_LOG_KEYS+=("$log_key")
    FEATURE_CADDY_PROFILES+=("$caddy_prof")
    FEATURE_HELP_TEXTS+=("$help_txt")
  done
}
init_feature_registry

feature_index_by_name() {
  local name="$1"
  local i
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    if [[ "${FEATURE_CLI_NAMES[$i]}" == "$name" ]]; then
      printf '%d' "$i"
      return 0
    fi
  done
  return 1
}

feature_names_csv() {
  local i out=""
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    out="${out:+${out}, }${FEATURE_CLI_NAMES[$i]}"
  done
  printf '%s' "$out"
}

usage() {
  cat >&2 <<'EOF'
usage:
  ops.sh allow-list [--caddyfile PATH] [--site DOMAIN]
  ops.sh allow-add [--caddyfile PATH] [--site DOMAIN] [--restart] <IP_OR_CIDR>
  ops.sh allow-remove [--caddyfile PATH] [--site DOMAIN] [--restart] <IP_OR_CIDR>
  ops.sh status [--caddyfile PATH] [--site DOMAIN] [--env-file PATH] [--bin PATH] [--lines N] [--skip-caddy-check]
  ops.sh check-config [--env-file PATH] [--bin PATH]
  ops.sh upgrade [--bin PATH] [--env-file PATH] [--base-url URL] [--no-rollback] [--with-ops] [--ops-path PATH] [--templates-dir DIR] <VERSION>
  ops.sh rollback [--bin PATH] [--env-file PATH]
  ops.sh feature list [--env-file PATH] [--skip-caddy-check]
  ops.sh feature enable [--env-file PATH] [--bin PATH] [--caddyfile PATH] [--site DOMAIN] [--push-max-bytes BYTES] [--with-auth-passthrough] [--skip-caddy-check] <NAME>
  ops.sh feature disable [--env-file PATH] [--bin PATH] [--skip-caddy-check] <NAME>
  ops.sh policy list [--env-file PATH]
  ops.sh policy allow-add [--env-file PATH] [--bin PATH] <RULE>
  ops.sh policy allow-remove [--env-file PATH] [--bin PATH] <RULE>
  ops.sh policy allow-clear [--env-file PATH] [--bin PATH]
  ops.sh policy block-add [--env-file PATH] [--bin PATH] <RULE>
  ops.sh policy block-remove [--env-file PATH] [--bin PATH] <RULE>
  ops.sh policy block-clear [--env-file PATH] [--bin PATH]

Manage Caddy allowlist IPs, inspect runtime health, upgrade/rollback gitrelay binaries,
toggle optional gitrelay features, and manage repository access policies.
Upgrade <VERSION> accepts a release tag (e.g. v0.2.2, nightly) or 'latest'.
Policy <RULE> accepts 'owner/repo' or 'owner/*' (case-insensitive; optional trailing '.git' stripped).

Feature names:
EOF
  local i
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    printf '  %-18s %s (%s)\n' \
      "${FEATURE_CLI_NAMES[$i]}" "${FEATURE_ENV_KEYS[$i]}" "${FEATURE_HELP_TEXTS[$i]}" >&2
  done
  cat >&2 <<'EOF'

Environment overrides:
  CADDYFILE             Path to Caddyfile (default: /etc/caddy/Caddyfile)
  RELAY_SITE            Target site block name if Caddyfile has multiple allowlists
  GITRELAY_ENV_FILE     Path to gitrelay env file (default: /etc/gitrelay/gitrelay.env)
  GITRELAY_BIN          Path to gitrelay binary (default: /usr/local/bin/gitrelay)
  OPS_SCRIPT_PATH       Path to ops.sh updated by --with-ops (default: current script path)
  CADDY_BIN             Caddy binary (default: caddy or /usr/local/bin/caddy)
  SYSTEMCTL_BIN         systemctl binary (default: systemctl)
  JOURNALCTL_BIN        journalctl binary (default: journalctl)
  SS_BIN                ss binary (default: ss)
  CURL_BIN              curl binary (default: curl)
  CURL_CONNECT_TIMEOUT  curl connect timeout in seconds for upgrade downloads (default: 15)
  CURL_MAX_TIME         curl max transfer time in seconds for upgrade downloads (default: 300)
  SHA256SUM_BIN         sha256sum binary (default: sha256sum)
  UNAME_BIN             uname binary (default: uname)
  INSTALL_BIN           install binary (default: install)
  TAR_BIN               tar binary (default: tar)
  BASH_BIN              bash binary (default: bash)
  FLOCK_BIN             flock binary (default: flock)
  HEALTHCHECK_ATTEMPTS  Healthcheck poll attempts after restart (default: 20)
  HEALTHCHECK_INTERVAL  Seconds between healthcheck attempts (default: 0.5)
  SKIP_CADDY_CHECK      Skip Caddy checks in status and feature commands (true/false/1/0, default: false)
EOF
}

resolve_caddy_bin() {
  if [[ -n "${CADDY_BIN:-}" ]]; then
    printf '%s' "$CADDY_BIN"
  elif command -v caddy >/dev/null 2>&1; then
    command -v caddy
  elif [[ -x /usr/local/bin/caddy ]]; then
    printf '%s' "/usr/local/bin/caddy"
  else
    printf '%s' "caddy"
  fi
}

parse_bool_value() {
  local lower
  lower="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  case "$lower" in
    1|t|true) printf '%s' "true" ;;
    0|f|false) printf '%s' "false" ;;
    *) return 1 ;;
  esac
}

resolve_default_ops_path() {
  local src="${BASH_SOURCE[0]}"
  local dir base
  dir="$(cd "$(dirname "$src")" && pwd -P)"
  base="$(basename "$src")"
  printf '%s/%s' "$dir" "$base"
}

CADDYFILE_PATH="${CADDYFILE:-/etc/caddy/Caddyfile}"
SITE_NAME="${RELAY_SITE:-}"
ENV_FILE_ENV_SET=false
if [[ "${GITRELAY_ENV_FILE+set}" == "set" ]]; then
  ENV_FILE="$GITRELAY_ENV_FILE"
  ENV_FILE_ENV_SET=true
else
  ENV_FILE="/etc/gitrelay/gitrelay.env"
fi
BIN_PATH="${GITRELAY_BIN:-/usr/local/bin/gitrelay}"
OPS_PATH_ENV="${OPS_SCRIPT_PATH:-}"
CADDY_CMD="$(resolve_caddy_bin)"
SYSTEMCTL_CMD="${SYSTEMCTL_BIN:-systemctl}"
JOURNALCTL_CMD="${JOURNALCTL_BIN:-journalctl}"
SS_CMD="${SS_BIN:-ss}"
CURL_CMD="${CURL_BIN:-curl}"
CURL_CONNECT_TIMEOUT_VAL="${CURL_CONNECT_TIMEOUT-15}"
CURL_MAX_TIME_VAL="${CURL_MAX_TIME-300}"
SHA256SUM_CMD="${SHA256SUM_BIN:-sha256sum}"
UNAME_CMD="${UNAME_BIN:-uname}"
INSTALL_CMD="${INSTALL_BIN:-install}"
TAR_CMD="${TAR_BIN:-tar}"
BASH_CMD="${BASH_BIN:-bash}"
FLOCK_CMD="${FLOCK_BIN:-flock}"
HC_ATTEMPTS="${HEALTHCHECK_ATTEMPTS:-20}"
HC_INTERVAL="${HEALTHCHECK_INTERVAL:-0.5}"
SKIP_CADDY_CHECK_RAW="${SKIP_CADDY_CHECK:-false}"
if ! SKIP_CADDY_CHECK_ENV="$(parse_bool_value "$SKIP_CADDY_CHECK_RAW")"; then
  echo "error: invalid SKIP_CADDY_CHECK '${SKIP_CADDY_CHECK_RAW}' (expected: true, false, 1, or 0)" >&2
  exit 1
fi

readonly AWK_IPV4_HELPERS='
  function is_digits(s) {
    return s ~ /^[0-9]+$/
  }
  function valid_ipv4(ip,    parts, n, i) {
    n = split(ip, parts, ".")
    if (n != 4) return 0
    for (i = 1; i <= 4; i++) {
      if (!is_digits(parts[i])) return 0
      if (length(parts[i]) > 1 && substr(parts[i], 1, 1) == "0") return 0
      if (parts[i] + 0 < 0 || parts[i] + 0 > 255) return 0
    }
    return 1
  }
'

readonly AWK_ENV_HELPERS='
  function parse_go_bool(v) {
    if (v == "1" || v == "t" || v == "T" || v == "true" || v == "TRUE" || v == "True") return "true"
    if (v == "0" || v == "f" || v == "F" || v == "false" || v == "FALSE" || v == "False") return "false"
    return "invalid"
  }
  function strip_quotes(v) {
    sub(/[ \t]+$/, "", v)
    if (length(v) >= 2 && ((substr(v, 1, 1) == "\"" && substr(v, length(v), 1) == "\"") || (substr(v, 1, 1) == "'"'"'" && substr(v, length(v), 1) == "'"'"'"))) {
      v = substr(v, 2, length(v) - 2)
    }
    return v
  }
  function parse_env_kv(raw_line, out,    line, eq) {
    line = raw_line
    sub(/\r$/, "", line)
    sub(/^[ \t]+/, "", line)
    if (line == "" || substr(line, 1, 1) == "#" || substr(line, 1, 1) == ";") return 0
    sub(/^export[ \t]+/, "", line)
    eq = index(line, "=")
    if (eq <= 1) return 0
    out["key"] = substr(line, 1, eq - 1)
    out["val"] = strip_quotes(substr(line, eq + 1))
    return 1
  }
'

readonly AWK_REPO_POLICY_HELPERS='
  function trim_ws(s) {
    sub(/^[ \t\r\n]+/, "", s)
    sub(/[ \t\r\n]+$/, "", s)
    return s
  }
  function is_valid_repo_owner(s) {
    if (length(s) < 1 || length(s) > 39) return 0
    return (s ~ /^[a-z0-9][a-z0-9-]*$/)
  }
  function is_valid_repo_name(s) {
    if (length(s) < 1 || length(s) > 100) return 0
    return (s ~ /^[a-z0-9._-]+$/)
  }
  function normalize_repo_rule(raw,    entry, slash, owner, repo) {
    entry = trim_ws(raw)
    if (entry == "") return ""
    slash = index(entry, "/")
    if (slash <= 1) return ""
    owner = tolower(substr(entry, 1, slash - 1))
    repo = tolower(substr(entry, slash + 1))
    if (index(repo, "/") > 0) return ""
    if (!is_valid_repo_owner(owner)) return ""
    if (repo == "*") return owner "/*"
    if (length(repo) >= 4 && substr(repo, length(repo) - 3) == ".git") {
      repo = substr(repo, 1, length(repo) - 4)
    }
    if (!is_valid_repo_name(repo) || repo == "." || repo == "..") return ""
    if (length(repo) >= 4 && substr(repo, length(repo) - 3) == ".git") return ""
    return owner "/" repo
  }
  function parse_repo_rule_list(raw, out_rules, out_err,    parts, n, i, seg, norm, seen, cnt) {
    delete out_rules
    out_err["bad"] = ""
    cnt = 0
    n = split(raw, parts, ",")
    for (i = 1; i <= n; i++) {
      seg = trim_ws(parts[i])
      if (seg == "") continue
      norm = normalize_repo_rule(seg)
      if (norm == "") {
        out_err["bad"] = seg
        return -1
      }
      if (!(norm in seen)) {
        seen[norm] = 1
        cnt++
        out_rules[cnt] = norm
      }
    }
    return cnt
  }
  function join_repo_rules(rules, cnt,    i, out) {
    out = ""
    for (i = 1; i <= cnt; i++) {
      out = (out == "" ? rules[i] : out "," rules[i])
    }
    return out
  }
'

join_lines_semicolon() {
  awk 'NR == 1 { s = $0; next } { s = s "; " $0 } END { print s }' <<< "$1"
}

OPS_LOCK_ACQUIRED=false

acquire_ops_lock() {
  local lock_file="$1"
  OPS_LOCK_ACQUIRED=false
  if command -v "$FLOCK_CMD" >/dev/null 2>&1 || [[ -x "$FLOCK_CMD" ]]; then
    exec 9>"$lock_file"
    if ! "$FLOCK_CMD" -w 30 9; then
      exec 9>&- || true
      echo "error: timed out waiting for lock ${lock_file}" >&2
      return 1
    fi
    OPS_LOCK_ACQUIRED=true
  fi
  return 0
}

release_ops_lock() {
  if [[ "$OPS_LOCK_ACQUIRED" == true ]]; then
    exec 9>&- || true
    OPS_LOCK_ACQUIRED=false
  fi
}

read_binary_version() {
  local bin="$1"
  local capture_stderr="${2:-false}"
  local raw=""
  if [[ "$capture_stderr" == true ]]; then
    if ! raw="$("$bin" --version 2>&1)"; then
      printf '%s' "$raw"
      return 1
    fi
  else
    if ! raw="$("$bin" --version 2>/dev/null)" || [[ -z "$raw" ]]; then
      return 1
    fi
  fi
  local first_line=""
  IFS= read -r first_line <<< "$raw"
  first_line="${first_line%$'\r'}"
  printf '%s' "$first_line"
}

validate_ip_or_cidr() {
  local input="$1"
  if [[ -z "$input" ]] || [[ "$input" =~ [[:space:]\#\{\}\;\"\'\\] ]]; then
    return 1
  fi

  awk -v val="$input" "${AWK_IPV4_HELPERS}"'
    function is_hex_group(s) {
      return (length(s) >= 1 && length(s) <= 4 && s ~ /^[0-9a-fA-F]+$/)
    }
    function valid_ipv6(ip,    last_colon, v4_tail, dbl, left, right, lparts, rparts, parts, n, ln, rn, i) {
      if (index(ip, ".") > 0) {
        last_colon = 0
        for (i = length(ip); i >= 1; i--) {
          if (substr(ip, i, 1) == ":") {
            last_colon = i
            break
          }
        }
        if (last_colon == 0) return 0
        v4_tail = substr(ip, last_colon + 1)
        if (!valid_ipv4(v4_tail)) return 0
        ip = substr(ip, 1, last_colon) "0:0"
      }
      if (ip !~ /^[0-9a-fA-F:]+$/) return 0
      if (index(ip, ":::") > 0) return 0
      dbl = index(ip, "::")
      if (dbl > 0) {
        left = substr(ip, 1, dbl - 1)
        right = substr(ip, dbl + 2)
        if (index(right, "::") > 0) return 0
        if (substr(left, 1, 1) == ":" || substr(left, length(left), 1) == ":") return 0
        if (substr(right, 1, 1) == ":" || substr(right, length(right), 1) == ":") return 0
        ln = (left == "" ? 0 : split(left, lparts, ":"))
        rn = (right == "" ? 0 : split(right, rparts, ":"))
        if (ln + rn >= 8) return 0
        for (i = 1; i <= ln; i++) {
          if (!is_hex_group(lparts[i])) return 0
        }
        for (i = 1; i <= rn; i++) {
          if (!is_hex_group(rparts[i])) return 0
        }
        return 1
      }
      if (substr(ip, 1, 1) == ":" || substr(ip, length(ip), 1) == ":") return 0
      n = split(ip, parts, ":")
      if (n != 8) return 0
      for (i = 1; i <= n; i++) {
        if (!is_hex_group(parts[i])) return 0
      }
      return 1
    }
    BEGIN {
      n = split(val, segs, "/")
      if (n > 2) exit 1
      addr = segs[1]
      has_prefix = (n == 2)
      prefix = (has_prefix ? segs[2] : "")
      if (has_prefix) {
        if (!is_digits(prefix)) exit 1
        if (length(prefix) > 1 && substr(prefix, 1, 1) == "0") exit 1
      }
      if (index(addr, ".") > 0 && index(addr, ":") == 0) {
        if (!valid_ipv4(addr)) exit 1
        if (has_prefix && (prefix + 0 < 0 || prefix + 0 > 32)) exit 1
        exit 0
      }
      if (index(addr, ":") > 0) {
        if (!valid_ipv6(addr)) exit 1
        if (has_prefix && (prefix + 0 < 0 || prefix + 0 > 128)) exit 1
        exit 0
      }
      exit 1
    }
  '
}

# Portable POSIX awk script that locates the target site's `@allowed remote_ip`
# directive and handles list / add / remove operations without disturbing other blocks.
run_caddyfile_awk() {
  local action="$1"
  local caddyfile="$2"
  local site="$3"
  local target_ip="$4"

  awk -v action="$action" -v target_site="$site" -v target_ip="$target_ip" '
    function trim(s) {
      sub(/^[ \t\r]+/, "", s)
      sub(/[ \t\r]+$/, "", s)
      return s
    }
    function find_comment_start(s,    i, ch, prev, in_dq, in_sq) {
      in_dq = 0
      in_sq = 0
      prev = ""
      for (i = 1; i <= length(s); i++) {
        ch = substr(s, i, 1)
        if (ch == "\"" && !in_sq && prev != "\\") {
          in_dq = !in_dq
        } else if (ch == "'"'"'" && !in_dq && prev != "\\") {
          in_sq = !in_sq
        } else if (ch == "#" && !in_dq && !in_sq) {
          if (i == 1 || prev == " " || prev == "\t") {
            return i
          }
        }
        prev = ch
      }
      return 0
    }
    function strip_comment(s,    idx) {
      idx = find_comment_start(s)
      return (idx > 0 ? substr(s, 1, idx - 1) : s)
    }
    function count_braces(s,    i, ch, prev, in_dq, in_sq, opens, closes) {
      in_dq = 0
      in_sq = 0
      prev = ""
      opens = 0
      closes = 0
      for (i = 1; i <= length(s); i++) {
        ch = substr(s, i, 1)
        if (ch == "\"" && !in_sq && prev != "\\") {
          in_dq = !in_dq
        } else if (ch == "'"'"'" && !in_dq && prev != "\\") {
          in_sq = !in_sq
        } else if (!in_dq && !in_sq) {
          if (ch == "{") opens++
          else if (ch == "}") closes++
        }
        prev = ch
      }
      brace_delta = opens - closes
      return opens
    }
    function normalize_label(tok) {
      gsub(/^https?:\/\//, "", tok)
      return tok
    }
    function header_matches(hdr, wanted,    tmp, parts, n, i, norm) {
      if (wanted == "") return 0
      tmp = hdr
      gsub(/,/, " ", tmp)
      n = split(tmp, parts, /[ \t]+/)
      for (i = 1; i <= n; i++) {
        if (parts[i] == "") continue
        norm = normalize_label(parts[i])
        if (parts[i] == wanted || norm == wanted) return 1
      }
      return 0
    }
    function split_comment_suffix(s,    idx) {
      idx = find_comment_start(s)
      if (idx > 0) {
        c_before = substr(s, 1, idx - 1)
        c_after = substr(s, idx)
        return
      }
      c_before = s
      c_after = ""
    }
    function apply_brace_delta() {
      depth += brace_delta
      if (depth < 0) {
        printf("error: unbalanced braces near line %d\n", NR) > "/dev/stderr"
        exit 2
      }
      if (depth == 0) {
        in_global = 0
        cur_site = ""
      }
    }
    {
      lines[NR] = $0
      raw = $0
      sub(/\r$/, "", raw)
      code = strip_comment(raw)
      trimmed = trim(code)
      opens = count_braces(code)

      if (depth == 0) {
        if (trimmed != "" && opens > 0) {
          idx = index(code, "{")
          hdr = trim(substr(code, 1, idx - 1))
          if (hdr == "") {
            in_global = 1
            cur_site = ""
          } else {
            in_global = 0
            cur_site = hdr
          }
          apply_brace_delta()
        }
        next
      }

      if (!in_global && trimmed ~ /^@allowed[ \t]+remote_ip([ \t]|$)/) {
        allow_count++
        allow_line[allow_count] = NR
        allow_site[allow_count] = cur_site
      }

      apply_brace_delta()
    }
    END {
      if (depth != 0) {
        printf("error: unclosed block in Caddyfile\n") > "/dev/stderr"
        exit 2
      }
      if (allow_count == 0) {
        printf("error: no `@allowed remote_ip` directive found in Caddyfile\n") > "/dev/stderr"
        exit 2
      }

      chosen = 0
      matches = 0
      if (target_site != "") {
        for (k = 1; k <= allow_count; k++) {
          if (header_matches(allow_site[k], target_site)) {
            matches++
            chosen = k
          }
        }
        if (matches == 0) {
          printf("error: site `%s` with `@allowed remote_ip` not found\n", target_site) > "/dev/stderr"
          exit 2
        }
        if (matches > 1) {
          printf("error: multiple `@allowed remote_ip` entries matched site `%s`\n", target_site) > "/dev/stderr"
          exit 2
        }
      } else {
        if (allow_count > 1) {
          printf("error: multiple `@allowed remote_ip` sites found; pass --site DOMAIN\n") > "/dev/stderr"
          exit 2
        }
        chosen = 1
      }

      ln = allow_line[chosen]
      site_label = allow_site[chosen]
      line_raw = lines[ln]
      cr = (line_raw ~ /\r$/ ? "\r" : "")
      sub(/\r$/, "", line_raw)

      match(line_raw, /^[ \t]*/)
      indent = substr(line_raw, 1, RLENGTH)
      rest = substr(line_raw, RLENGTH + 1)

      split_comment_suffix(rest)
      body = c_before
      trailing_ws = ""
      if (match(body, /[ \t]+$/)) {
        trailing_ws = substr(body, RSTART, RLENGTH)
        body = substr(body, 1, RSTART - 1)
      }
      comment_part = (c_after != "" ? (trailing_ws != "" ? trailing_ws : " ") c_after : "")

      sub(/^@allowed[ \t]+remote_ip[ \t]*/, "", body)
      n_ips = split(trim(body), ips, /[ \t]+/)
      if (trim(body) == "") n_ips = 0

      if (action == "list") {
        printf("site: %s\n", site_label)
        printf("allowlist:")
        for (i = 1; i <= n_ips; i++) printf(" %s", ips[i])
        printf("\n")
        exit 0
      }

      found_idx = 0
      for (i = 1; i <= n_ips; i++) {
        if (ips[i] == target_ip) {
          found_idx = i
          break
        }
      }

      if (action == "add") {
        if (found_idx > 0) {
          printf("unchanged: %s already in allowlist for %s\n", target_ip, site_label) > "/dev/stderr"
          exit 10
        }
        n_ips++
        ips[n_ips] = target_ip
      } else if (action == "remove") {
        if (found_idx == 0) {
          printf("unchanged: %s not in allowlist for %s\n", target_ip, site_label) > "/dev/stderr"
          exit 10
        }
        if (n_ips <= 1) {
          printf("error: cannot remove last allowlist entry `%s` for %s\n", target_ip, site_label) > "/dev/stderr"
          exit 2
        }
        new_n = 0
        for (i = 1; i <= n_ips; i++) {
          if (i != found_idx) {
            new_n++
            new_ips[new_n] = ips[i]
          }
        }
        n_ips = new_n
        for (i = 1; i <= n_ips; i++) ips[i] = new_ips[i]
      }

      joined = ""
      for (i = 1; i <= n_ips; i++) {
        joined = (joined == "" ? ips[i] : joined " " ips[i])
      }
      lines[ln] = indent "@allowed remote_ip " joined comment_part cr

      for (i = 1; i <= NR; i++) {
        print lines[i]
      }
    }
  ' "$caddyfile"
}

check_caddy_443_listeners() {
  local mode="$1" # "post-reload" or "status"
  if ! command -v "$SS_CMD" >/dev/null 2>&1; then
    if [[ "$mode" == "status" ]]; then
      printf '[WARN] ss command not found; skipped :443 listener check\n'
      return 2
    fi
    return 0
  fi

  local ss_out
  if ! ss_out="$("$SS_CMD" -tlnp 2>/dev/null)"; then
    if [[ "$mode" == "status" ]]; then
      printf '[WARN] failed to inspect :443 listeners via ss\n'
      return 2
    fi
    return 0
  fi

  local result
  result="$(awk '
    {
      # ss -tlnp columns: State Recv-Q Send-Q Local_Address:Port Peer_Address:Port Process
      if (NF < 4 || $4 !~ /(^|:)443$/) next
      total_443++
      if ($0 ~ /"caddy"/) {
        caddy_443++
        if (match($0, /pid=[0-9]+/)) {
          p = substr($0, RSTART + 4, RLENGTH - 4)
          pid_count[p]++
        }
      }
    }
    END {
      max_pid = 0
      for (p in pid_count) {
        if (pid_count[p] > max_pid) max_pid = pid_count[p]
      }
      printf "%d %d %d\n", total_443 + 0, caddy_443 + 0, max_pid + 0
    }
  ' <<< "$ss_out")"

  local total_443 caddy_443 max_pid
  read -r total_443 caddy_443 max_pid <<< "$result"

  if (( max_pid > 1 )); then
    printf "[WARN] Caddy has %d listeners on :443 in the same PID (stale SO_REUSEPORT socket?); re-run with --restart or run \`systemctl restart caddy\`\n" "$max_pid"
    return 2
  fi
  if (( caddy_443 > 1 )); then
    printf '[WARN] multiple Caddy processes (%d listeners) bound to :443\n' "$caddy_443"
    return 2
  fi
  if [[ "$mode" == "status" ]]; then
    if (( caddy_443 == 1 )); then
      printf '[OK] :443 single Caddy listener verified\n'
      return 0
    elif (( total_443 == 1 )); then
      printf '[WARN] 1 listener on :443 (process details hidden; run as root to confirm single Caddy PID)\n'
      return 2
    else
      printf '[WARN] %d listeners detected on :443 for Caddy\n' "$total_443"
      return 2
    fi
  fi
  return 0
}

cmd_allow_list() {
  if [[ ! -r "$CADDYFILE_PATH" ]]; then
    echo "error: Caddyfile not readable: ${CADDYFILE_PATH}" >&2
    exit 1
  fi
  run_caddyfile_awk list "$CADDYFILE_PATH" "$SITE_NAME" ""
}

cmd_allow_modify() {
  local action="$1"
  local ip="$2"
  local do_restart="$3"

  if ! validate_ip_or_cidr "$ip"; then
    echo "error: invalid IP or CIDR '${ip}'" >&2
    exit 1
  fi
  if [[ ! -r "$CADDYFILE_PATH" || ! -w "$CADDYFILE_PATH" ]]; then
    echo "error: Caddyfile must be readable and writable: ${CADDYFILE_PATH}" >&2
    exit 1
  fi

  local tmp_rendered=""
  local err_file=""
  cleanup_mod() {
    rm -f "$tmp_rendered" "$err_file"
    release_ops_lock
    trap - RETURN
  }
  trap cleanup_mod RETURN

  if ! acquire_ops_lock "${CADDYFILE_PATH}.ops.lock"; then
    return 1
  fi

  local rc
  tmp_rendered="$(mktemp "${CADDYFILE_PATH}.tmp.XXXXXX")"
  err_file="$(mktemp)"

  set +e
  run_caddyfile_awk "$action" "$CADDYFILE_PATH" "$SITE_NAME" "$ip" > "$tmp_rendered" 2> "$err_file"
  rc=$?
  set -e

  if (( rc == 10 )); then
    cat "$err_file"
    return 0
  elif (( rc != 0 )); then
    cat "$err_file" >&2
    return 1
  fi

  local backup_file="${CADDYFILE_PATH}.bak.ops"
  cp -p "$CADDYFILE_PATH" "$backup_file"

  chmod --reference="$CADDYFILE_PATH" "$tmp_rendered" 2>/dev/null || chmod 0644 "$tmp_rendered"
  chown --reference="$CADDYFILE_PATH" "$tmp_rendered" 2>/dev/null || true
  mv -f "$tmp_rendered" "$CADDYFILE_PATH"

  local validate_err
  if ! validate_err="$("$CADDY_CMD" validate --config "$CADDYFILE_PATH" --adapter caddyfile 2>&1)"; then
    cp -p "$backup_file" "$CADDYFILE_PATH"
    echo "error: caddy validate failed; restored ${backup_file} and skipped reload:" >&2
    echo "$validate_err" >&2
    return 1
  fi

  local caddy_op="reload"
  if [[ "$do_restart" == true ]]; then
    caddy_op="restart"
  fi

  local reload_err=""
  if ! "$SYSTEMCTL_CMD" "$caddy_op" caddy; then
    reload_err="systemctl ${caddy_op} caddy failed"
  elif ! "$SYSTEMCTL_CMD" is-active --quiet caddy; then
    reload_err="caddy is not active after ${caddy_op}"
  fi

  if [[ -n "$reload_err" ]]; then
    echo "warn: ${reload_err}; rolling back ${CADDYFILE_PATH} from ${backup_file}" >&2
    local restored=false
    local recovered=false
    if cp -p "$backup_file" "$CADDYFILE_PATH"; then
      restored=true
      if [[ "$do_restart" == true ]]; then
        if "$SYSTEMCTL_CMD" restart caddy && "$SYSTEMCTL_CMD" is-active --quiet caddy; then
          recovered=true
        fi
      else
        if { "$SYSTEMCTL_CMD" reload caddy || "$SYSTEMCTL_CMD" restart caddy; } \
          && "$SYSTEMCTL_CMD" is-active --quiet caddy; then
          recovered=true
        fi
      fi
    fi
    if [[ "$recovered" == true ]]; then
      echo "error: ${reload_err}; restored ${backup_file} and caddy recovered" >&2
    elif [[ "$restored" == true ]]; then
      echo "error: ${reload_err}; restored ${backup_file} but caddy recovery failed; manual intervention required" >&2
    else
      echo "error: ${reload_err}; failed to restore ${backup_file} and recover caddy; manual intervention required" >&2
    fi
    return 1
  fi

  local list_out list_joined
  list_out="$(run_caddyfile_awk list "$CADDYFILE_PATH" "$SITE_NAME" "")"
  list_joined="$(join_lines_semicolon "$list_out")"
  if [[ "$action" == "add" ]]; then
    printf 'added: %s (%s)\n' "$ip" "$list_joined"
  else
    printf 'removed: %s (%s)\n' "$ip" "$list_joined"
  fi

  check_caddy_443_listeners "post-reload" || true
  return 0
}

resolve_listen_addr() {
  if [[ ! -f "$ENV_FILE" ]]; then
    printf '%s' "127.0.0.1:8080"
    return 0
  fi
  awk "${AWK_ENV_HELPERS}"'
    BEGIN { val = "" }
    {
      if (parse_env_kv($0, kv) && kv["key"] == "LISTEN_ADDR") {
        val = kv["val"]
      }
    }
    END {
      if (val == "") val = "127.0.0.1:8080"
      printf "%s", val
    }
  ' "$ENV_FILE"
}

read_env_feature_state() {
  local file="$1"
  local i
  if [[ ! -f "$file" ]]; then
    for (( i = 0; i < ${#FEATURE_ENV_KEYS[@]}; i++ )); do
      printf '%s|0|%s\n' "${FEATURE_ENV_KEYS[$i]}" "${FEATURE_DEFAULTS[$i]}"
    done
    printf 'GIT_PUSH_MAX_BYTES|0|134217728\n'
    return 0
  fi

  local feat_spec=""
  for (( i = 0; i < ${#FEATURE_ENV_KEYS[@]}; i++ )); do
    feat_spec="${feat_spec:+${feat_spec},}${FEATURE_ENV_KEYS[$i]}=${FEATURE_DEFAULTS[$i]}"
  done

  awk -v feat_spec="$feat_spec" "${AWK_ENV_HELPERS}"'
    BEGIN {
      n = split(feat_spec, entries, ",")
      for (i = 1; i <= n; i++) {
        eq = index(entries[i], "=")
        k = substr(entries[i], 1, eq - 1)
        d = substr(entries[i], eq + 1)
        bkeys[i] = k
        bdef[k] = d
        bseen[k] = 0
        braw[k] = ""
        is_bkey[k] = 1
      }
      pmax_seen = 0
      pmax_raw = ""
    }
    {
      if (!parse_env_kv($0, kv)) next
      k = kv["key"]
      if (k in is_bkey) {
        bseen[k] = 1
        braw[k] = kv["val"]
      } else if (k == "GIT_PUSH_MAX_BYTES") {
        pmax_seen = 1
        pmax_raw = kv["val"]
      }
    }
    END {
      for (i = 1; i <= n; i++) {
        k = bkeys[i]
        val = (bseen[k] ? parse_go_bool(braw[k]) : bdef[k])
        printf "%s|%d|%s\n", k, bseen[k], val
      }
      pmax_val = (pmax_seen ? pmax_raw : "134217728")
      printf "GIT_PUSH_MAX_BYTES|%d|%s\n", pmax_seen, pmax_val
    }
  ' "$file"
}

# Populated by load_env_feature_state (indexed parallel to FEATURE_ENV_KEYS).
ENV_FEAT_VALS=()
ENV_FEAT_SEENS=()
ENV_PMAX_SEEN="0"
ENV_PMAX_VAL="134217728"

load_env_feature_state() {
  local file="$1"
  local state_lines
  state_lines="$(read_env_feature_state "$file")"
  ENV_FEAT_VALS=()
  ENV_FEAT_SEENS=()
  ENV_PMAX_SEEN="0"
  ENV_PMAX_VAL="134217728"
  local key seen val
  while IFS='|' read -r key seen val; do
    [[ -z "$key" ]] && continue
    if [[ "$key" == "GIT_PUSH_MAX_BYTES" ]]; then
      ENV_PMAX_SEEN="$seen"
      ENV_PMAX_VAL="$val"
    else
      ENV_FEAT_SEENS+=("$seen")
      ENV_FEAT_VALS+=("$val")
    fi
  done <<< "$state_lines"
  if [[ ${#ENV_FEAT_VALS[@]} -ne ${#FEATURE_ENV_KEYS[@]} ]]; then
    echo "error: internal feature state mismatch (parsed ${#ENV_FEAT_VALS[@]} values, expected ${#FEATURE_ENV_KEYS[@]})" >&2
    return 1
  fi
}

resolve_feature_flags() {
  load_env_feature_state "$ENV_FILE"

  local status="ok"
  local reasons=""
  local summary=""
  local i
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    if [[ "${ENV_FEAT_VALS[$i]}" == "invalid" ]]; then
      status="warn"
      reasons="${reasons:+${reasons}; }invalid boolean for ${FEATURE_ENV_KEYS[$i]}"
    fi
    summary="${summary:+${summary} }${FEATURE_STATUS_KEYS[$i]}=${ENV_FEAT_VALS[$i]}"
  done

  local auth_idx push_idx
  auth_idx="$(feature_index_by_name "auth-passthrough")"
  push_idx="$(feature_index_by_name "push")"
  if [[ "${ENV_FEAT_VALS[$push_idx]}" == "true" && "${ENV_FEAT_VALS[$auth_idx]}" == "false" ]]; then
    status="warn"
    reasons="${reasons:+${reasons}; }ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true"
  fi

  printf '%s\t%s\t%s\n' "$status" "$summary" "$reasons"
}

read_env_repo_policy_raw() {
  local file="$1"
  if [[ ! -f "$file" ]]; then
    printf 'ALLOWED_REPOS=\n'
    printf 'BLOCKED_REPOS=\n'
    return 0
  fi
  LC_ALL=C awk "${AWK_ENV_HELPERS}"'
    BEGIN {
      allow_raw = ""
      block_raw = ""
    }
    {
      if (!parse_env_kv($0, kv)) next
      if (kv["key"] == "ALLOWED_REPOS") {
        allow_raw = kv["val"]
      } else if (kv["key"] == "BLOCKED_REPOS") {
        block_raw = kv["val"]
      }
    }
    END {
      printf "ALLOWED_REPOS=%s\n", allow_raw
      printf "BLOCKED_REPOS=%s\n", block_raw
    }
  ' "$file"
}

ENV_ALLOW_REPOS_RAW=""
ENV_BLOCK_REPOS_RAW=""

load_env_repo_policy_raw() {
  local file="$1"
  local lines
  lines="$(read_env_repo_policy_raw "$file")"
  ENV_ALLOW_REPOS_RAW=""
  ENV_BLOCK_REPOS_RAW=""
  local line key val
  while IFS= read -r line; do
    [[ -z "$line" ]] && continue
    key="${line%%=*}"
    val="${line#*=}"
    if [[ "$key" == "ALLOWED_REPOS" ]]; then
      ENV_ALLOW_REPOS_RAW="$val"
    elif [[ "$key" == "BLOCKED_REPOS" ]]; then
      ENV_BLOCK_REPOS_RAW="$val"
    fi
  done <<< "$lines"
}

validate_and_normalize_repo_rule() {
  local raw_rule="$1"
  LC_ALL=C REPO_RULE="$raw_rule" awk "${AWK_REPO_POLICY_HELPERS}"'
    BEGIN {
      raw = ENVIRON["REPO_RULE"]
      if (index(raw, ",") > 0) exit 1
      norm = normalize_repo_rule(raw)
      if (norm == "") exit 1
      printf "%s", norm
    }
  '
}

parse_repo_policy_list_csv() {
  local raw_list="$1"
  LC_ALL=C REPO_RAW_LIST="$raw_list" awk "${AWK_REPO_POLICY_HELPERS}"'
    BEGIN {
      cnt = parse_repo_rule_list(ENVIRON["REPO_RAW_LIST"], rules, err)
      if (cnt < 0) {
        printf "invalid\t%s\n", err["bad"]
        exit 0
      }
      printf "ok\t%s\n", join_repo_rules(rules, cnt)
    }
  '
}

analyze_repo_policy_csv() {
  local allow_csv="$1"
  local block_csv="$2"
  LC_ALL=C REPO_ALLOW_LIST="$allow_csv" REPO_BLOCK_LIST="$block_csv" awk '
    BEGIN {
      n_allow = split(ENVIRON["REPO_ALLOW_LIST"], a_parts, ",")
      allow_cnt = 0
      for (i = 1; i <= n_allow; i++) {
        if (a_parts[i] == "") continue
        allow_cnt++
        allow_rules[allow_cnt] = a_parts[i]
      }

      n_block = split(ENVIRON["REPO_BLOCK_LIST"], b_parts, ",")
      block_cnt = 0
      for (i = 1; i <= n_block; i++) {
        if (b_parts[i] == "") continue
        block_cnt++
        rule = b_parts[i]
        slash = index(rule, "/")
        owner = substr(rule, 1, slash - 1)
        repo = substr(rule, slash + 1)
        if (repo == "*") {
          blocked_owners[owner] = 1
        } else {
          blocked_repos[rule] = 1
        }
      }

      s_cnt = 0
      if (allow_cnt > 0 && block_cnt > 0) {
        for (i = 1; i <= allow_cnt; i++) {
          rule = allow_rules[i]
          slash = index(rule, "/")
          owner = substr(rule, 1, slash - 1)
          repo = substr(rule, slash + 1)
          if (repo == "*") {
            if (owner in blocked_owners) {
              s_cnt++
              shad_allow[s_cnt] = rule
              shad_block[s_cnt] = owner "/*"
            }
          } else {
            if (owner in blocked_owners) {
              s_cnt++
              shad_allow[s_cnt] = rule
              shad_block[s_cnt] = owner "/*"
            } else if (rule in blocked_repos) {
              s_cnt++
              shad_allow[s_cnt] = rule
              shad_block[s_cnt] = rule
            }
          }
        }
      }

      for (i = 2; i <= s_cnt; i++) {
        key_a = shad_allow[i]
        key_b = shad_block[i]
        j = i - 1
        while (j >= 1 && shad_allow[j] > key_a) {
          shad_allow[j + 1] = shad_allow[j]
          shad_block[j + 1] = shad_block[j]
          j--
        }
        shad_allow[j + 1] = key_a
        shad_block[j + 1] = key_b
      }

      if (allow_cnt == 0 && block_cnt == 0) {
        mode = "unrestricted"
      } else if (allow_cnt > 0 && block_cnt == 0) {
        mode = "allowlist-only"
      } else if (allow_cnt == 0 && block_cnt > 0) {
        mode = "blocklist-only"
      } else if (s_cnt == allow_cnt) {
        mode = "deny-all"
      } else {
        mode = "allowlist-with-blocklist"
      }

      printf "mode\t%s\n", mode
      for (i = 1; i <= s_cnt; i++) {
        printf "shadow\t%s\t%s\n", shad_allow[i], shad_block[i]
      }
    }
  '
}

print_repo_policy_warnings() {
  local analysis="$1"
  local kind col1 col2 mode=""
  while IFS=$'\t' read -r kind col1 col2; do
    if [[ "$kind" == "mode" ]]; then
      mode="$col1"
    elif [[ "$kind" == "shadow" ]]; then
      printf 'warning: ALLOWED_REPOS rule %s is shadowed by BLOCKED_REPOS rule %s\n' "$col1" "$col2"
    fi
  done <<< "$analysis"
  if [[ "$mode" == "deny-all" ]]; then
    printf 'warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories\n'
  fi
}

resolve_repo_policy() {
  load_env_repo_policy_raw "$ENV_FILE"
  local allow_parsed block_parsed allow_st allow_val block_st block_val
  allow_parsed="$(parse_repo_policy_list_csv "$ENV_ALLOW_REPOS_RAW")"
  block_parsed="$(parse_repo_policy_list_csv "$ENV_BLOCK_REPOS_RAW")"
  IFS=$'\t' read -r allow_st allow_val <<< "$allow_parsed"
  IFS=$'\t' read -r block_st block_val <<< "$block_parsed"

  local status="ok"
  local reasons=""
  local allow_disp block_disp
  local policy_mode="invalid"
  if [[ "$allow_st" == "ok" ]]; then
    allow_disp="${allow_val:-(empty)}"
  else
    status="warn"
    allow_disp="invalid"
    reasons="${reasons:+${reasons}; }invalid rule in ALLOWED_REPOS: ${allow_val}"
  fi
  if [[ "$block_st" == "ok" ]]; then
    block_disp="${block_val:-(empty)}"
  else
    status="warn"
    block_disp="invalid"
    reasons="${reasons:+${reasons}; }invalid rule in BLOCKED_REPOS: ${block_val}"
  fi

  if [[ "$allow_st" == "ok" && "$block_st" == "ok" ]]; then
    local analysis kind col1 col2
    analysis="$(analyze_repo_policy_csv "$allow_val" "$block_val")"
    while IFS=$'\t' read -r kind col1 col2; do
      if [[ "$kind" == "mode" ]]; then
        policy_mode="$col1"
      elif [[ "$kind" == "shadow" ]]; then
        status="warn"
        reasons="${reasons:+${reasons}; }ALLOWED_REPOS rule ${col1} is shadowed by BLOCKED_REPOS rule ${col2}"
      fi
    done <<< "$analysis"
    if [[ "$policy_mode" == "deny-all" ]]; then
      status="warn"
      reasons="${reasons:+${reasons}; }all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories"
    fi
  fi

  printf '%s\tallow=%s block=%s mode=%s\t%s\n' "$status" "$allow_disp" "$block_disp" "$policy_mode" "$reasons"
}

validate_loopback_listen_addr() {
  local addr="$1"
  if [[ -z "$addr" ]] || [[ "$addr" =~ [[:space:]] ]]; then
    return 1
  fi
  awk -v addr="$addr" "${AWK_IPV4_HELPERS}"'
    function valid_port(p) {
      if (!is_digits(p)) return 0
      if (length(p) > 1 && substr(p, 1, 1) == "0") return 0
      return (p + 0 >= 1 && p + 0 <= 65535)
    }
    function valid_loopback_ipv4(ip,    parts) {
      if (!valid_ipv4(ip)) return 0
      split(ip, parts, ".")
      return (parts[1] + 0 == 127)
    }
    BEGIN {
      if (substr(addr, 1, 1) == "[") {
        rb = index(addr, "]")
        if (rb <= 2 || substr(addr, rb + 1, 1) != ":") exit 1
        host = tolower(substr(addr, 2, rb - 2))
        port = substr(addr, rb + 2)
        if (!valid_port(port)) exit 1
        if (host == "::1" || host == "0:0:0:0:0:0:0:1") exit 0
        if (substr(host, 1, 7) == "::ffff:" && valid_loopback_ipv4(substr(host, 8))) exit 0
        exit 1
      }
      colon = index(addr, ":")
      if (colon <= 1) exit 1
      host = tolower(substr(addr, 1, colon - 1))
      port = substr(addr, colon + 1)
      if (index(port, ":") > 0) exit 1
      if (!valid_port(port)) exit 1
      if (host == "localhost" || valid_loopback_ipv4(host)) exit 0
      exit 1
    }
  '
}

run_gitrelay_healthcheck() {
  local listen_addr="$1"
  local raw_err=""
  local rc=0
  if raw_err="$(LISTEN_ADDR="$listen_addr" "$BIN_PATH" healthcheck 2>&1 >/dev/null)"; then
    return 0
  else
    rc=$?
  fi
  if [[ -n "$raw_err" ]]; then
    awk '
      {
        sub(/\r$/, "")
        gsub(/[ \t\r]+/, " ")
        sub(/^ /, "")
        sub(/ $/, "")
        if ($0 != "") last = $0
      }
      END {
        if (last != "") printf "%s", last
      }
    ' <<< "$raw_err"
  fi
  return "$rc"
}

CHECK_CONFIG_OUT=""
CHECK_CONFIG_ERR=""

run_gitrelay_check_config() {
  local bin_path="$1"
  local env_file="${2:-}"
  local require_env_file="${3:-false}"

  CHECK_CONFIG_OUT=""
  CHECK_CONFIG_ERR=""

  if [[ ! -x "$bin_path" ]]; then
    CHECK_CONFIG_ERR="gitrelay binary not found or not executable: ${bin_path}"
    return 1
  fi

  if [[ -z "$env_file" ]]; then
    if [[ "$require_env_file" == true ]]; then
      CHECK_CONFIG_ERR="env file path must not be empty"
      return 1
    fi
  elif [[ ! -e "$env_file" ]]; then
    if [[ "$require_env_file" == true ]]; then
      CHECK_CONFIG_ERR="env file not found: ${env_file}"
      return 1
    fi
  elif [[ ! -r "$env_file" ]]; then
    CHECK_CONFIG_ERR="env file not readable: ${env_file}"
    return 1
  elif [[ ! -f "$env_file" ]]; then
    CHECK_CONFIG_ERR="env file is not a regular file: ${env_file}"
    return 1
  fi

  local out_tmp err_tmp
  out_tmp="$(mktemp)" || return 1
  err_tmp="$(mktemp)" || { rm -f "$out_tmp"; return 1; }

  local clean_path="${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"
  local rc=0

  if [[ -n "$env_file" && -f "$env_file" ]]; then
    env -i "PATH=${clean_path}" "$bin_path" check-config --env-file "$env_file" >"$out_tmp" 2>"$err_tmp" || rc=$?
    if (( rc == 2 )); then
      local kv_tmp=""
      kv_tmp="$(mktemp)" || { rm -f "$out_tmp" "$err_tmp"; return 1; }
      : > "$out_tmp"
      : > "$err_tmp"
      local awk_rc=0
      LC_ALL=C awk -v file="$env_file" '
        function is_known_env_key(k) {
          return (k == "LISTEN_ADDR" || k == "MAX_CONCURRENT" || k == "REQUESTS_PER_SECOND" || k == "REQUEST_BURST" || k == "GIT_REQUEST_MAX_BYTES" || k == "GIT_PUSH_MAX_BYTES" || k == "ENABLE_AUTH_PASSTHROUGH" || k == "ENABLE_PUSH" || k == "ENABLE_RELEASE_DOWNLOAD" || k == "ENABLE_ARCHIVE_DOWNLOAD" || k == "ENABLE_RAW_DOWNLOAD" || k == "ENABLE_LFS" || k == "ENABLE_RELEASE_METADATA" || k == "ENABLE_LANDING_PAGE" || k == "ALLOWED_REPOS" || k == "BLOCKED_REPOS" || k == "GOMEMLIMIT" || k == "GOMAXPROCS")
        }
        function parse_strict_val(raw, out_err,    v, c1, rest, q, val, trailing, i, n, ch, esc) {
          out_err["err"] = ""
          v = raw
          sub(/^[ \t]+/, "", v)
          if (v == "") return ""
          c1 = substr(v, 1, 1)
          if (c1 == "'"'"'") {
            rest = substr(v, 2)
            q = index(rest, "'"'"'")
            if (q == 0) {
              out_err["err"] = "unterminated single-quoted value"
              return ""
            }
            val = substr(rest, 1, q - 1)
            trailing = substr(rest, q + 1)
            if (trailing ~ /[^ \t]/) {
              out_err["err"] = "unexpected characters after closing single quote"
              return ""
            }
            return val
          }
          if (c1 == "\"") {
            val = ""
            n = length(v)
            for (i = 2; i <= n; i++) {
              ch = substr(v, i, 1)
              if (ch == "\\") {
                i++
                if (i > n) {
                  out_err["err"] = "unterminated double-quoted value"
                  return ""
                }
                esc = substr(v, i, 1)
                if (esc == "\"" || esc == "\\" || esc == "$") {
                  val = val esc
                } else if (esc == "n") {
                  val = val "\n"
                } else if (esc == "r") {
                  val = val "\r"
                } else if (esc == "t") {
                  val = val "\t"
                } else {
                  val = val "\\" esc
                }
              } else if (ch == "\"") {
                trailing = substr(v, i + 1)
                if (trailing ~ /[^ \t]/) {
                  out_err["err"] = "unexpected characters after closing double quote"
                  return ""
                }
                return val
              } else {
                val = val ch
              }
            }
            out_err["err"] = "unterminated double-quoted value"
            return ""
          }
          sub(/[ \t]+$/, "", v)
          return v
        }
        BEGIN {
          had_err = 0
          n_keys = 0
        }
        {
          line = $0
          if (NR == 1) {
            sub(/^\357\273\277/, "", line)
          }
          sub(/\r$/, "", line)
          sub(/^[ \t]+/, "", line)
          if (line == "" || substr(line, 1, 1) == "#" || substr(line, 1, 1) == ";") next

          if (line ~ /^export[ \t]+/) {
            rest = line
            sub(/^export[ \t]+/, "", rest)
            eq = index(rest, "=")
            exp_key = (eq > 1 ? substr(rest, 1, eq - 1) : "")
            sub(/[ \t]+$/, "", exp_key)
            if (exp_key ~ /^[A-Za-z_][A-Za-z0-9_]*$/) {
              printf "%s:%d: %s: '\''export'\'' prefix is not supported in systemd EnvironmentFile\n", file, NR, exp_key > "/dev/stderr"
            } else {
              printf "%s:%d: '\''export'\'' prefix is not supported in systemd EnvironmentFile\n", file, NR > "/dev/stderr"
            }
            had_err = 1
            next
          }

          eq = index(line, "=")
          if (eq == 0) {
            printf "%s:%d: malformed line: missing '\''='\''\n", file, NR > "/dev/stderr"
            had_err = 1
            next
          }
          key = substr(line, 1, eq - 1)
          sub(/[ \t]+$/, "", key)
          if (key == "") {
            printf "%s:%d: malformed line: empty key\n", file, NR > "/dev/stderr"
            had_err = 1
            next
          }
          if (key !~ /^[A-Za-z_][A-Za-z0-9_]*$/) {
            printf "%s:%d: malformed line: invalid configuration key\n", file, NR > "/dev/stderr"
            had_err = 1
            next
          }
          if (!is_known_env_key(key)) {
            printf "%s:%d: unknown configuration key \"%s\"\n", file, NR, key > "/dev/stderr"
            had_err = 1
            next
          }

          raw_val = substr(line, eq + 1)
          val = parse_strict_val(raw_val, qerr)
          if (qerr["err"] != "") {
            printf "%s:%d: %s: %s\n", file, NR, key, qerr["err"] > "/dev/stderr"
            had_err = 1
            next
          }

          if (!(key in seen)) {
            seen[key] = 1
            order[++n_keys] = key
          }
          vals[key] = val
        }
        END {
          if (had_err) exit 78
          for (i = 1; i <= n_keys; i++) {
            k = order[i]
            printf "%s=%s%c", k, vals[k], 0
          }
        }
      ' "$env_file" >"$kv_tmp" 2>"$err_tmp" || awk_rc=$?
      if (( awk_rc != 0 )); then
        rm -f "$kv_tmp"
        rc=$awk_rc
      else
        local env_args=()
        local kv_entry=""
        while IFS= read -r -d '' kv_entry; do
          env_args+=("$kv_entry")
        done < "$kv_tmp"
        rm -f "$kv_tmp"
        rc=0
        env -i "PATH=${clean_path}" ${env_args[@]+"${env_args[@]}"} "$bin_path" check-config >"$out_tmp" 2>"$err_tmp" || rc=$?
      fi
    fi
  else
    env -i "PATH=${clean_path}" "$bin_path" check-config >"$out_tmp" 2>"$err_tmp" || rc=$?
  fi

  CHECK_CONFIG_OUT="$(cat "$out_tmp")"
  CHECK_CONFIG_ERR="$(cat "$err_tmp")"
  rm -f "$out_tmp" "$err_tmp"
  return "$rc"
}

cmd_check_config() {
  local require_env_file="${1:-false}"
  local rc=0
  run_gitrelay_check_config "$BIN_PATH" "$ENV_FILE" "$require_env_file" || rc=$?
  if (( rc == 0 )); then
    if [[ -n "$CHECK_CONFIG_ERR" ]]; then
      printf '%s\n' "$CHECK_CONFIG_ERR" >&2
    fi
    if [[ -n "$CHECK_CONFIG_OUT" ]]; then
      printf '%s\n' "$CHECK_CONFIG_OUT"
    fi
    return 0
  fi
  if (( rc == 2 )); then
    echo "error: ${BIN_PATH} does not support check-config" >&2
    return 1
  fi
  if [[ -n "$CHECK_CONFIG_ERR" ]]; then
    printf '%s\n' "$CHECK_CONFIG_ERR" >&2
  else
    echo "error: config validation failed (exit ${rc})" >&2
  fi
  return "$rc"
}

check_systemd_unit() {
  local unit="$1"
  local state
  state="$("$SYSTEMCTL_CMD" is-active "$unit" 2>/dev/null || true)"
  if [[ "$state" == "active" ]]; then
    printf '[OK] systemd %s: active\n' "$unit"
    return 0
  fi
  printf '[FAIL] systemd %s: %s\n' "$unit" "${state:-unknown}"
  return 1
}

read_systemd_unit_property() {
  local unit="$1"
  local prop="$2"
  local val=""
  if ! val="$("$SYSTEMCTL_CMD" show -p "$prop" --value "$unit" 2>/dev/null)"; then
    return 1
  fi
  val="$(awk -v prop="$prop" '
    {
      sub(/\r$/, "")
      sub(/^[ \t]+/, "")
      sub(/[ \t]+$/, "")
      if ($0 != "") {
        prefix = prop "="
        if (index($0, prefix) == 1) {
          $0 = substr($0, length(prefix) + 1)
        }
        print $0
        exit 0
      }
    }
  ' <<< "$val")"
  if [[ -z "$val" || "$val" == "n/a" ]]; then
    return 1
  fi
  printf '%s' "$val"
  return 0
}

read_latest_startup_log_line() {
  local window="${1:-500}"
  if ! command -v "$JOURNALCTL_CMD" >/dev/null 2>&1 && [[ ! -x "$JOURNALCTL_CMD" ]]; then
    return 0
  fi

  local -a pipe_rc=()
  local inv_id=""
  if inv_id="$(read_systemd_unit_property gitrelay InvocationID)"; then
    if "$JOURNALCTL_CMD" -u gitrelay "_SYSTEMD_INVOCATION_ID=${inv_id}" --no-pager -o cat 2>/dev/null \
      | awk '/"msg":"service started"/{print; exit}'; then
      return 0
    else
      pipe_rc=("${PIPESTATUS[@]}")
      if (( (pipe_rc[0] == 0 || pipe_rc[0] == 141) && pipe_rc[1] == 0 )); then
        return 0
      fi
    fi
  fi

  local active_ts=""
  if active_ts="$(read_systemd_unit_property gitrelay ActiveEnterTimestamp)"; then
    if "$JOURNALCTL_CMD" -u gitrelay --since "$active_ts" --no-pager -o cat 2>/dev/null \
      | awk '/"msg":"service started"/{line=$0} END{if (line != "") print line}'; then
      return 0
    fi
  fi

  "$JOURNALCTL_CMD" -u gitrelay -n "$window" --no-pager -o cat 2>/dev/null \
    | awk '/"msg":"service started"/{line=$0} END{if (line != "") print line}' || true
}

extract_startup_log_bool() {
  local started_line="$1"
  local log_key="$2"
  if [[ "$started_line" != *"\"${log_key}\":"* ]]; then
    return 1
  fi
  if [[ "$started_line" == *"\"${log_key}\":true"* ]]; then
    printf 'true'
  elif [[ "$started_line" == *"\"${log_key}\":false"* ]]; then
    printf 'false'
  else
    printf 'unknown'
  fi
  return 0
}

extract_startup_log_string() {
  local started_line="$1"
  local log_key="$2"
  LC_ALL=C awk -v line="$started_line" -v key="$log_key" '
    BEGIN {
      needle = "\"" key "\":\""
      pos = index(line, needle)
      if (pos == 0) exit 1
      rest = substr(line, pos + length(needle))
      endq = index(rest, "\"")
      if (endq == 0) exit 1
      printf "%s", substr(rest, 1, endq - 1)
      exit 0
    }
  '
}

extract_startup_log_uint() {
  local started_line="$1"
  local log_key="$2"
  LC_ALL=C awk -v line="$started_line" -v key="$log_key" '
    BEGIN {
      needle = "\"" key "\":"
      pos = index(line, needle)
      if (pos == 0) exit 1
      rest = substr(line, pos + length(needle))
      if (match(rest, /^[0-9]+/)) {
        printf "%s", substr(rest, 1, RLENGTH)
        exit 0
      }
      printf "unknown"
      exit 0
    }
  '
}

canonicalize_repo_policy_csv() {
  local csv="$1"
  LC_ALL=C REPO_LIST="$csv" awk '
    BEGIN {
      n = split(ENVIRON["REPO_LIST"], parts, ",")
      cnt = 0
      for (i = 1; i <= n; i++) {
        if (parts[i] == "") continue
        if (!(parts[i] in seen)) {
          seen[parts[i]] = 1
          cnt++
          rules[cnt] = parts[i]
        }
      }
      for (i = 2; i <= cnt; i++) {
        key = rules[i]
        j = i - 1
        while (j >= 1 && rules[j] > key) {
          rules[j + 1] = rules[j]
          j--
        }
        rules[j + 1] = key
      }
      out = ""
      for (i = 1; i <= cnt; i++) {
        out = (out == "" ? rules[i] : out "," rules[i])
      }
      printf "%s", out
    }
  '
}

compute_repo_policy_sha256() {
  local csv="$1"
  local canonical sum_out
  canonical="$(canonicalize_repo_policy_csv "$csv")"
  if ! sum_out="$(printf '%s' "$canonical" | "$SHA256SUM_CMD" 2>/dev/null)"; then
    return 1
  fi
  awk '{ print tolower($1) }' <<< "$sum_out"
}

check_feature_runtime_drift() {
  local started_line="$1"
  load_env_feature_state "$ENV_FILE"

  local mismatches=""
  local i log_key def_val disk_val running_val
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    disk_val="${ENV_FEAT_VALS[$i]}"
    if [[ "$disk_val" == "invalid" ]]; then
      continue
    fi
    log_key="${FEATURE_LOG_KEYS[$i]}"
    def_val="${FEATURE_DEFAULTS[$i]}"

    if running_val="$(extract_startup_log_bool "$started_line" "$log_key")"; then
      if [[ "$running_val" != "$disk_val" ]]; then
        mismatches="${mismatches:+${mismatches}, }${log_key}(disk=${disk_val}, running=${running_val})"
      fi
    elif [[ "$disk_val" != "$def_val" ]]; then
      mismatches="${mismatches:+${mismatches}, }${log_key}(disk=${disk_val}, running=absent)"
    fi
  done

  if validate_push_max_bytes "$ENV_PMAX_VAL"; then
    local running_pmax=""
    if running_pmax="$(extract_startup_log_uint "$started_line" "git_push_max_bytes")"; then
      if [[ "$running_pmax" != "$ENV_PMAX_VAL" ]]; then
        mismatches="${mismatches:+${mismatches}, }git_push_max_bytes(disk=${ENV_PMAX_VAL}, running=${running_pmax})"
      fi
    fi
  fi

  if [[ -n "$mismatches" ]]; then
    printf 'runtime drift: %s; run systemctl restart gitrelay' "$mismatches"
  fi
}

check_repo_policy_runtime_drift() {
  local started_line="$1"
  load_env_repo_policy_raw "$ENV_FILE"

  local allow_parsed block_parsed allow_st allow_val block_st block_val
  allow_parsed="$(parse_repo_policy_list_csv "$ENV_ALLOW_REPOS_RAW")"
  block_parsed="$(parse_repo_policy_list_csv "$ENV_BLOCK_REPOS_RAW")"
  IFS=$'\t' read -r allow_st allow_val <<< "$allow_parsed"
  IFS=$'\t' read -r block_st block_val <<< "$block_parsed"

  local mismatches=""
  local disk_bool running_val running_sha disk_sha

  if [[ "$allow_st" == "ok" ]]; then
    if running_sha="$(extract_startup_log_string "$started_line" "repo_allowlist_sha256")" \
      && disk_sha="$(compute_repo_policy_sha256 "$allow_val")" \
      && [[ -n "$disk_sha" ]]; then
      if [[ "$running_sha" != "$disk_sha" ]]; then
        mismatches="${mismatches:+${mismatches}, }repo_allowlist_sha256(disk=${disk_sha}, running=${running_sha})"
      fi
    else
      disk_bool="false"
      [[ -n "$allow_val" ]] && disk_bool="true"
      if running_val="$(extract_startup_log_bool "$started_line" "repo_allowlist_enabled")"; then
        if [[ "$running_val" != "$disk_bool" ]]; then
          mismatches="${mismatches:+${mismatches}, }repo_allowlist_enabled(disk=${disk_bool}, running=${running_val})"
        fi
      elif [[ "$disk_bool" != "false" ]]; then
        mismatches="${mismatches:+${mismatches}, }repo_allowlist_enabled(disk=${disk_bool}, running=absent)"
      fi
    fi
  fi

  if [[ "$block_st" == "ok" ]]; then
    if running_sha="$(extract_startup_log_string "$started_line" "repo_blocklist_sha256")" \
      && disk_sha="$(compute_repo_policy_sha256 "$block_val")" \
      && [[ -n "$disk_sha" ]]; then
      if [[ "$running_sha" != "$disk_sha" ]]; then
        mismatches="${mismatches:+${mismatches}, }repo_blocklist_sha256(disk=${disk_sha}, running=${running_sha})"
      fi
    else
      disk_bool="false"
      [[ -n "$block_val" ]] && disk_bool="true"
      if running_val="$(extract_startup_log_bool "$started_line" "repo_blocklist_enabled")"; then
        if [[ "$running_val" != "$disk_bool" ]]; then
          mismatches="${mismatches:+${mismatches}, }repo_blocklist_enabled(disk=${disk_bool}, running=${running_val})"
        fi
      elif [[ "$disk_bool" != "false" ]]; then
        mismatches="${mismatches:+${mismatches}, }repo_blocklist_enabled(disk=${disk_bool}, running=absent)"
      fi
    fi
  fi

  if [[ -n "$mismatches" ]]; then
    printf 'runtime drift: %s; run systemctl restart gitrelay' "$mismatches"
  fi
}

cmd_status() {
  local log_lines="$1"
  local skip_caddy_check="${2:-false}"
  local fail_count=0
  local warn_count=0
  local caddy_issue=false
  local gitrelay_active=true

  if ! check_systemd_unit gitrelay; then
    fail_count=$((fail_count + 1))
    gitrelay_active=false
  fi

  if [[ "$skip_caddy_check" == true ]]; then
    printf '[INFO] caddy: skipped systemd unit, :443 listener, and Caddyfile allowlist checks (--skip-caddy-check)\n'
  elif ! check_systemd_unit caddy; then
    fail_count=$((fail_count + 1))
    caddy_issue=true
  fi

  local listen_addr="127.0.0.1:8080"
  local listen_valid=true
  local env_readable=true
  if [[ -r "$ENV_FILE" || ! -e "$ENV_FILE" ]]; then
    listen_addr="$(resolve_listen_addr)"
  else
    printf '[FAIL] env file not readable: %s\n' "$ENV_FILE"
    fail_count=$((fail_count + 1))
    listen_valid=false
    env_readable=false
  fi

  if [[ -x "$BIN_PATH" ]]; then
    local bin_version=""
    if bin_version="$(read_binary_version "$BIN_PATH")"; then
      printf '[OK] version: %s\n' "$bin_version"
    else
      printf '[WARN] version: unavailable (%s --version failed)\n' "$BIN_PATH"
      warn_count=$((warn_count + 1))
    fi
  fi

  if [[ "$env_readable" == true && -x "$BIN_PATH" ]]; then
    local cfg_rc=0
    run_gitrelay_check_config "$BIN_PATH" "$ENV_FILE" false || cfg_rc=$?
    if (( cfg_rc == 0 )); then
      if [[ -f "$ENV_FILE" ]]; then
        printf '[OK] config: valid (%s)\n' "$ENV_FILE"
      else
        printf '[OK] config: valid (defaults; %s not present)\n' "$ENV_FILE"
      fi
    elif (( cfg_rc == 2 )); then
      printf '[WARN] config: skipped (%s does not support check-config)\n' "$BIN_PATH"
      warn_count=$((warn_count + 1))
    else
      local cfg_summary=""
      cfg_summary="$(join_lines_semicolon "$CHECK_CONFIG_ERR")"
      if [[ -n "$cfg_summary" ]]; then
        printf '[FAIL] config: %s\n' "$cfg_summary"
      else
        printf '[FAIL] config: validation failed (exit %d)\n' "$cfg_rc"
      fi
      fail_count=$((fail_count + 1))
    fi
  fi

  local startup_log_line=""
  if [[ "$env_readable" == true ]]; then
    if [[ "$gitrelay_active" == true ]]; then
      local startup_window=500
      if (( log_lines > startup_window )); then
        startup_window="$log_lines"
      fi
      startup_log_line="$(read_latest_startup_log_line "$startup_window")"
      if [[ -z "$startup_log_line" ]]; then
        printf '[WARN] runtime drift: unable to verify against active startup log (no "service started" entry found in journalctl)\n'
        warn_count=$((warn_count + 1))
      fi
    fi

    local feat_line feat_status feat_summary feat_reason feat_drift
    feat_line="$(resolve_feature_flags)"
    IFS=$'\t' read -r feat_status feat_summary feat_reason <<< "$feat_line"
    if [[ -n "$startup_log_line" ]]; then
      feat_drift="$(check_feature_runtime_drift "$startup_log_line")"
      if [[ -n "$feat_drift" ]]; then
        feat_status="warn"
        feat_reason="${feat_reason:+${feat_reason}; }${feat_drift}"
      fi
    fi
    if [[ "$feat_status" == "ok" ]]; then
      printf '[OK] features: %s\n' "$feat_summary"
    else
      printf '[WARN] features: %s (%s)\n' "$feat_summary" "$feat_reason"
      warn_count=$((warn_count + 1))
    fi

    local policy_line policy_status policy_summary policy_reason policy_drift
    policy_line="$(resolve_repo_policy)"
    IFS=$'\t' read -r policy_status policy_summary policy_reason <<< "$policy_line"
    if [[ -n "$startup_log_line" ]]; then
      policy_drift="$(check_repo_policy_runtime_drift "$startup_log_line")"
      if [[ -n "$policy_drift" ]]; then
        policy_status="warn"
        policy_reason="${policy_reason:+${policy_reason}; }${policy_drift}"
      fi
    fi
    if [[ "$policy_status" == "ok" ]]; then
      printf '[OK] repo_policy: %s\n' "$policy_summary"
    else
      printf '[WARN] repo_policy: %s (%s)\n' "$policy_summary" "$policy_reason"
      warn_count=$((warn_count + 1))
    fi
  fi

  if [[ "$listen_valid" == true ]] && ! validate_loopback_listen_addr "$listen_addr"; then
    printf '[FAIL] LISTEN_ADDR is not a valid loopback host:port: %s\n' "$listen_addr"
    fail_count=$((fail_count + 1))
    listen_valid=false
  fi

  if [[ "$listen_valid" == true && "$gitrelay_active" == true && -n "$startup_log_line" ]]; then
    local running_listen=""
    if running_listen="$(extract_startup_log_string "$startup_log_line" "listen")"; then
      if [[ "$running_listen" != "$listen_addr" ]]; then
        printf '[WARN] listen: runtime drift: listen(disk=%s, running=%s); run systemctl restart gitrelay\n' "$listen_addr" "$running_listen"
        warn_count=$((warn_count + 1))
      fi
    fi
  fi

  if [[ "$listen_valid" == false ]]; then
    printf '[FAIL] gitrelay healthcheck: skipped due to invalid LISTEN_ADDR\n'
    fail_count=$((fail_count + 1))
    printf '[FAIL] metrics: skipped due to invalid LISTEN_ADDR\n'
    fail_count=$((fail_count + 1))
  else
    if [[ ! -x "$BIN_PATH" ]]; then
      printf '[FAIL] gitrelay healthcheck: binary missing or not executable at %s\n' "$BIN_PATH"
      fail_count=$((fail_count + 1))
    else
      local hc_err=""
      if hc_err="$(run_gitrelay_healthcheck "$listen_addr")"; then
        printf '[OK] gitrelay healthcheck (%s): passed\n' "$listen_addr"
      else
        if [[ -n "$hc_err" ]]; then
          printf '[FAIL] gitrelay healthcheck (%s): failed (%s)\n' "$listen_addr" "$hc_err"
        else
          printf '[FAIL] gitrelay healthcheck (%s): failed\n' "$listen_addr"
        fi
        fail_count=$((fail_count + 1))
      fi
    fi

    local metrics_url="http://${listen_addr}/metrics"
    local metrics_body metrics_summary
    if metrics_body="$("$CURL_CMD" -fsS --max-time 5 --noproxy '*' "$metrics_url" 2>/dev/null)" \
      && metrics_summary="$(awk '
        /^gitrelay_requests_total[ \t]+/          && NF == 2 && $2 ~ /^[0-9]+$/ { req = $2; has_req = 1 }
        /^gitrelay_active_requests[ \t]+/         && NF == 2 && $2 ~ /^[0-9]+$/ { act = $2; has_act = 1 }
        /^gitrelay_upstream_errors_total[ \t]+/   && NF == 2 && $2 ~ /^[0-9]+$/ { uerr = $2; has_uerr = 1 }
        /^gitrelay_uptime_seconds[ \t]+/          && NF == 2 && $2 ~ /^[0-9]+$/ { up = $2; has_up = 1 }
        /^gitrelay_receive_pack_total[ \t]+/      && NF == 2 && $2 ~ /^[0-9]+$/ { rpack = $2; has_rpack = 1 }
        /^gitrelay_release_downloads_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { reldl = $2; has_reldl = 1 }
        /^gitrelay_archive_downloads_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { arcdl = $2; has_arcdl = 1 }
        /^gitrelay_raw_downloads_total[ \t]+/     && NF == 2 && $2 ~ /^[0-9]+$/ { rawdl = $2; has_rawdl = 1 }
        /^gitrelay_lfs_batch_total[ \t]+/         && NF == 2 && $2 ~ /^[0-9]+$/ { lfsb = $2; has_lfsb = 1 }
        /^gitrelay_lfs_downloads_total[ \t]+/     && NF == 2 && $2 ~ /^[0-9]+$/ { lfsdl = $2; has_lfsdl = 1 }
        /^gitrelay_release_metadata_requests_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { rmeta = $2; has_rmeta = 1 }
        /^gitrelay_rejected_repo_policy_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { rpol = $2; has_rpol = 1 }
        END {
          if (!has_req || !has_act || !has_uerr || !has_up) exit 1
          out = sprintf("requests=%s active=%s upstream_errors=%s uptime_s=%s", req, act, uerr, up)
          if (has_rpack) out = out sprintf(" receive_pack=%s", rpack)
          if (has_reldl) out = out sprintf(" release_downloads=%s", reldl)
          if (has_arcdl) out = out sprintf(" archive_downloads=%s", arcdl)
          if (has_rawdl) out = out sprintf(" raw_downloads=%s", rawdl)
          if (has_lfsb) out = out sprintf(" lfs_batch=%s", lfsb)
          if (has_lfsdl) out = out sprintf(" lfs_downloads=%s", lfsdl)
          if (has_rmeta) out = out sprintf(" release_metadata=%s", rmeta)
          if (has_rpol) out = out sprintf(" rejected_repo_policy=%s", rpol)
          printf "%s", out
        }
      ' <<< "$metrics_body")"; then
      printf '[OK] metrics (%s): %s\n' "$metrics_url" "$metrics_summary"
    else
      printf '[FAIL] metrics (%s): unreachable or incomplete payload\n' "$metrics_url"
      fail_count=$((fail_count + 1))
    fi
  fi

  if [[ "$skip_caddy_check" == false ]]; then
    local ss_rc=0
    set +e
    check_caddy_443_listeners "status"
    ss_rc=$?
    set -e
    if (( ss_rc == 2 )); then
      warn_count=$((warn_count + 1))
      caddy_issue=true
    fi

    if [[ ! -r "$CADDYFILE_PATH" ]]; then
      printf '[FAIL] Caddyfile allowlist (%s): file not readable\n' "$CADDYFILE_PATH"
      fail_count=$((fail_count + 1))
      caddy_issue=true
    else
      local allow_summary allow_err
      allow_err="$(mktemp)"
      if allow_summary="$(run_caddyfile_awk list "$CADDYFILE_PATH" "$SITE_NAME" "" 2>"$allow_err")"; then
        printf '[OK] allowlist: %s\n' "$(join_lines_semicolon "$allow_summary")"
      else
        printf '[FAIL] Caddyfile allowlist (%s): %s\n' "$CADDYFILE_PATH" "$(tr '\n' ' ' < "$allow_err" | sed 's/ $//')"
        fail_count=$((fail_count + 1))
        caddy_issue=true
      fi
      rm -f "$allow_err"
    fi
  fi

  if ! command -v "$JOURNALCTL_CMD" >/dev/null 2>&1; then
    printf '[WARN] journalctl command not found; skipped log summary\n'
    warn_count=$((warn_count + 1))
  else
    local j_out
    if ! j_out="$("$JOURNALCTL_CMD" -u gitrelay -n "$log_lines" --no-pager -o cat 2>/dev/null)"; then
      printf '[WARN] failed to read journalctl for gitrelay\n'
      warn_count=$((warn_count + 1))
    else
      local err_lines err_count
      err_lines="$(grep -E '"level":"(ERROR|WARN)"|"error_kind":' <<< "$j_out" || true)"
      if [[ -z "$err_lines" ]]; then
        printf '[OK] journalctl (last %d lines): 0 recent error/warn entries\n' "$log_lines"
      else
        err_count="$(wc -l <<< "$err_lines" | tr -d ' ')"
        printf '[INFO] journalctl (last %d lines): %s error/warn entries (showing up to last 5):\n' "$log_lines" "$err_count"
        tail -n 5 <<< "$err_lines" | sed 's/^/  /'
      fi
    fi
  fi

  if [[ "$skip_caddy_check" == false && "$caddy_issue" == true ]]; then
    printf '[INFO] hint: using a non-Caddy reverse proxy (e.g. Nginx)? Pass --skip-caddy-check or set SKIP_CADDY_CHECK=true\n'
  fi

  printf 'Summary: failures=%d, warnings=%d\n' "$fail_count" "$warn_count"
  if (( fail_count > 0 )); then
    return 1
  fi
  return 0
}

resolve_validated_listen_addr() {
  if [[ -e "$ENV_FILE" && ! -r "$ENV_FILE" ]]; then
    echo "error: env file not readable: ${ENV_FILE}" >&2
    return 1
  fi
  local listen_addr
  listen_addr="$(resolve_listen_addr)"
  if ! validate_loopback_listen_addr "$listen_addr"; then
    echo "error: LISTEN_ADDR is not a valid loopback host:port: ${listen_addr}" >&2
    return 1
  fi
  printf '%s' "$listen_addr"
}

print_gitrelay_journal_tail() {
  local since_ts="${1:-}"
  if ! command -v "$JOURNALCTL_CMD" >/dev/null 2>&1 && [[ ! -x "$JOURNALCTL_CMD" ]]; then
    return 0
  fi

  local j_args=(-u gitrelay -n 5 --no-pager -o cat)
  if [[ -n "$since_ts" ]]; then
    j_args+=(--since "$since_ts")
  fi

  local j_out=""
  if ! j_out="$("$JOURNALCTL_CMD" "${j_args[@]}" 2>/dev/null)"; then
    return 0
  fi

  if [[ -z "$j_out" ]]; then
    return 0
  fi

  local j_tail=""
  j_tail="$(awk '
    {
      sub(/\r$/, "")
      if ($0 ~ /[^ \t]/) {
        lines[++n] = $0
      }
    }
    END {
      start = n - 4
      if (start < 1) start = 1
      for (i = start; i <= n; i++) {
        print "  " lines[i]
      }
    }
  ' <<< "$j_out")"

  if [[ -n "$j_tail" ]]; then
    echo "recent gitrelay journalctl output:" >&2
    printf '%s\n' "$j_tail" >&2
  fi
}

wait_for_gitrelay_healthy() {
  local listen_addr="$1"
  local since_ts="${2:-}"
  local attempts="$HC_ATTEMPTS"
  local interval="$HC_INTERVAL"
  if [[ ! "$attempts" =~ ^[0-9]+$ ]] || (( 10#$attempts <= 0 )); then
    attempts=20
  fi

  local ok=0
  local unit_failed=0
  local last_hc_err=""
  local hc_err=""
  local unit_state=""
  local attempt_count=0
  local i
  for (( i = 1; i <= 10#$attempts; i++ )); do
    attempt_count="$i"
    hc_err=""
    if hc_err="$(run_gitrelay_healthcheck "$listen_addr")"; then
      ok=1
      break
    fi
    if [[ -n "$hc_err" ]]; then
      last_hc_err="$hc_err"
    fi

    unit_state="$("$SYSTEMCTL_CMD" is-active gitrelay 2>/dev/null || true)"
    if [[ "$unit_state" == "failed" ]]; then
      unit_failed=1
      break
    fi

    if (( i < 10#$attempts )); then
      sleep "$interval"
    fi
  done

  if (( ok != 1 )); then
    local detail=""
    if [[ -n "$last_hc_err" ]]; then
      detail=": ${last_hc_err}"
    fi
    if (( unit_failed == 1 )); then
      echo "error: gitrelay service entered failed state after ${attempt_count} healthcheck attempt(s) (${listen_addr})${detail}" >&2
    else
      echo "error: gitrelay healthcheck (${listen_addr}) failed after ${attempts} attempts${detail}" >&2
    fi
    print_gitrelay_journal_tail "$since_ts"
    return 1
  fi
  if ! "$SYSTEMCTL_CMD" is-active --quiet gitrelay; then
    echo "error: gitrelay service is not active after restart" >&2
    print_gitrelay_journal_tail "$since_ts"
    return 1
  fi
  return 0
}

restart_gitrelay_and_wait() {
  local listen_addr="$1"
  local restart_err="${2:-}"
  local restart_since
  restart_since="$(date -u '+%Y-%m-%d %H:%M:%S UTC')"
  if ! "$SYSTEMCTL_CMD" restart gitrelay; then
    if [[ -n "$restart_err" ]]; then
      echo "$restart_err" >&2
    fi
    return 1
  fi
  wait_for_gitrelay_healthy "$listen_addr" "$restart_since"
}

atomic_install_file() {
  local src="$1"
  local dst="$2"
  local mode="$3"
  local dst_dir
  dst_dir="$(dirname "$dst")"
  mkdir -p "$dst_dir"
  local tmp_dst
  tmp_dst="$(mktemp "${dst}.tmp.XXXXXX")"
  if ! "$INSTALL_CMD" -m "$mode" "$src" "$tmp_dst"; then
    rm -f "$tmp_dst"
    return 1
  fi
  if ! mv -f "$tmp_dst" "$dst"; then
    rm -f "$tmp_dst"
    return 1
  fi
  return 0
}

atomic_install_bin() {
  atomic_install_file "$1" "$2" 0755
}

resolve_canonical_path() {
  local raw="$1"
  local resolved=""
  if command -v realpath >/dev/null 2>&1 && resolved="$(realpath -m -- "$raw" 2>/dev/null)"; then
    printf '%s' "$resolved"
    return 0
  fi
  local probe="$raw"
  local suffix=""
  while [[ ! -e "$probe" && "$probe" != "/" && "$probe" != "." ]]; do
    local base
    base="$(basename "$probe")"
    if [[ -n "$suffix" ]]; then
      suffix="${base}/${suffix}"
    else
      suffix="$base"
    fi
    probe="$(dirname "$probe")"
  done
  local resolved_base
  if [[ -d "$probe" ]]; then
    resolved_base="$(cd "$probe" && pwd -P)"
  else
    local parent
    parent="$(cd "$(dirname "$probe")" && pwd -P)"
    resolved_base="${parent%/}/$(basename "$probe")"
  fi
  if [[ -n "$suffix" ]]; then
    printf '%s/%s' "${resolved_base%/}" "$suffix"
  else
    printf '%s' "$resolved_base"
  fi
}

validate_templates_dir() {
  local dir="$1"
  if [[ -z "$dir" ]]; then
    echo "error: --templates-dir requires a non-empty directory path" >&2
    return 1
  fi
  if [[ "$dir" == ".." || "$dir" == "../"* || "$dir" == *"/.." || "$dir" == *"/../"* ]]; then
    echo "error: --templates-dir must not contain '..' path components: '${dir}'" >&2
    return 1
  fi
  local resolved
  if ! resolved="$(resolve_canonical_path "$dir")"; then
    echo "error: unable to resolve --templates-dir '${dir}'" >&2
    return 1
  fi
  local protected
  for protected in /etc/systemd/system /etc/gitrelay /etc/caddy /etc/nginx; do
    if [[ "$resolved" == "$protected" || "$resolved" == "${protected}/"* ]]; then
      echo "error: --templates-dir refuses to write into protected live directory '${protected}'" >&2
      return 1
    fi
  done
  return 0
}

maybe_print_ops_bundle_hint() {
  local sums_file="$1"
  if awk '
    $2 == "gitrelay-ops.tar.gz" || $2 == "*gitrelay-ops.tar.gz" { n++ }
    END { exit (n == 1 ? 0 : 1) }
  ' "$sums_file"; then
    printf 'hint: release includes gitrelay-ops.tar.gz; re-run with --with-ops to also update ops.sh\n'
  fi
}

validate_ops_archive_entries() {
  local archive_path="$1"
  local entries
  if ! entries="$(LC_ALL=C "$TAR_CMD" -tzf "$archive_path" 2>&1)"; then
    echo "error: failed to inspect ops bundle archive: ${entries}" >&2
    return 1
  fi
  if [[ -z "$entries" ]]; then
    echo "error: ops bundle archive is empty" >&2
    return 1
  fi

  local raw_entries=()
  local expected_types=()
  local has_ops=false
  local entry norm_entry deploy_base
  while IFS= read -r entry; do
    if [[ -z "$entry" ]]; then
      continue
    fi
    if [[ "$entry" == /* || "$entry" == *\\* || "$entry" == ".." || "$entry" == "../"* || "$entry" == *"/.." || "$entry" == *"/../"* ]]; then
      echo "error: unsafe path in ops bundle archive: '${entry}'" >&2
      return 1
    fi
    norm_entry="$entry"
    if [[ "$norm_entry" == "./"* ]]; then
      norm_entry="${norm_entry#./}"
    fi
    case "$norm_entry" in
      scripts/ops.sh)
        raw_entries+=("$entry")
        expected_types+=("-")
        has_ops=true
        ;;
      scripts|scripts/|deploy|deploy/)
        raw_entries+=("$entry")
        expected_types+=("d")
        ;;
      deploy/*)
        deploy_base="${norm_entry#deploy/}"
        if [[ -z "$deploy_base" || "$deploy_base" == *"/"* || "$deploy_base" == "." || "$deploy_base" == ".." ]]; then
          echo "error: unexpected path in ops bundle archive: '${entry}'" >&2
          return 1
        fi
        raw_entries+=("$entry")
        expected_types+=("-")
        ;;
      *)
        echo "error: unexpected path in ops bundle archive: '${entry}'" >&2
        return 1
        ;;
    esac
  done <<< "$entries"

  if (( ${#raw_entries[@]} == 0 )); then
    echo "error: ops bundle archive is empty" >&2
    return 1
  fi

  local verbose_entries_out
  if ! verbose_entries_out="$(LC_ALL=C "$TAR_CMD" -tzvf "$archive_path" 2>&1)"; then
    echo "error: failed to inspect ops bundle archive entry types: ${verbose_entries_out}" >&2
    return 1
  fi

  local verbose_lines=()
  local vline
  while IFS= read -r vline; do
    if [[ -z "$vline" ]]; then
      continue
    fi
    verbose_lines+=("$vline")
  done <<< "$verbose_entries_out"

  if (( ${#verbose_lines[@]} != ${#raw_entries[@]} )); then
    echo "error: ops bundle archive entry listing mismatch" >&2
    return 1
  fi

  local i entry_type expected_type
  for (( i = 0; i < ${#raw_entries[@]}; i++ )); do
    entry="${raw_entries[$i]}"
    expected_type="${expected_types[$i]}"
    entry_type="${verbose_lines[$i]:0:1}"
    if [[ "$entry_type" != "-" && "$entry_type" != "d" ]]; then
      echo "error: disallowed entry type '${entry_type}' in ops bundle archive: '${entry}'" >&2
      return 1
    fi
    if [[ "$entry_type" != "$expected_type" ]]; then
      echo "error: unexpected entry type '${entry_type}' for '${entry}' in ops bundle archive" >&2
      return 1
    fi
  done

  if [[ "$has_ops" != true ]]; then
    echo "error: ops bundle archive does not contain scripts/ops.sh" >&2
    return 1
  fi

  return 0
}

upgrade_ops_bundle() {
  local tmp_dir="$1"
  local base_url="$2"
  local ops_path="$3"
  local templates_dir="$4"
  local ops_bundle="gitrelay-ops.tar.gz"

  local ops_checksum_line
  if ! ops_checksum_line="$(awk -v asset="$ops_bundle" '
    $2 == asset || $2 == "*" asset { line = $0; n++ }
    END { if (n == 1) print line; else exit 1 }
  ' "${tmp_dir}/SHA256SUMS")"; then
    echo "error: SHA256SUMS does not contain a unique entry for ${ops_bundle}" >&2
    return 1
  fi

  if ! "$CURL_CMD" -fsSL --connect-timeout "$CURL_CONNECT_TIMEOUT_VAL" --max-time "$CURL_MAX_TIME_VAL" -o "${tmp_dir}/${ops_bundle}" "${base_url}/${ops_bundle}"; then
    echo "error: failed to download ${base_url}/${ops_bundle}" >&2
    return 1
  fi

  if ! (cd "$tmp_dir" && printf '%s\n' "$ops_checksum_line" | "$SHA256SUM_CMD" -c - >/dev/null 2>&1); then
    echo "error: SHA256 checksum verification failed for ${ops_bundle}" >&2
    return 1
  fi

  if ! validate_ops_archive_entries "${tmp_dir}/${ops_bundle}"; then
    return 1
  fi

  local extract_dir="${tmp_dir}/ops-extract"
  mkdir -p "$extract_dir"
  local tar_extract_cmd=("$TAR_CMD")
  if "$TAR_CMD" --version 2>/dev/null | grep -qi 'gnu tar'; then
    tar_extract_cmd+=(--no-same-owner --no-same-permissions)
  fi
  if ! "${tar_extract_cmd[@]}" -xzf "${tmp_dir}/${ops_bundle}" -C "$extract_dir"; then
    echo "error: failed to extract ${ops_bundle}" >&2
    return 1
  fi

  local canonical_extract_dir
  if ! canonical_extract_dir="$(resolve_canonical_path "$extract_dir")"; then
    echo "error: unable to resolve extraction directory '${extract_dir}'" >&2
    return 1
  fi
  local extract_prefix="${canonical_extract_dir%/}/"

  local staged_scripts_dir="${extract_dir}/scripts"
  local canonical_scripts_dir
  if [[ ! -d "$staged_scripts_dir" || -L "$staged_scripts_dir" ]] \
    || ! canonical_scripts_dir="$(resolve_canonical_path "$staged_scripts_dir")" \
    || [[ "$canonical_scripts_dir" != "${extract_prefix}"* ]]; then
    echo "error: extracted scripts directory is missing or not a safe directory" >&2
    return 1
  fi

  local staged_ops="${staged_scripts_dir}/ops.sh"
  local canonical_staged_ops
  if [[ ! -f "$staged_ops" || -L "$staged_ops" ]]; then
    echo "error: extracted scripts/ops.sh is missing or not a regular file" >&2
    return 1
  fi
  if ! canonical_staged_ops="$(resolve_canonical_path "$staged_ops")" \
    || [[ "$canonical_staged_ops" != "${extract_prefix}"* ]]; then
    echo "error: extracted scripts/ops.sh resolves outside extraction directory" >&2
    return 1
  fi

  local staged_deploy_dir="${extract_dir}/deploy"
  if [[ -e "$staged_deploy_dir" || -L "$staged_deploy_dir" ]]; then
    local canonical_deploy_dir
    if [[ ! -d "$staged_deploy_dir" || -L "$staged_deploy_dir" ]] \
      || ! canonical_deploy_dir="$(resolve_canonical_path "$staged_deploy_dir")" \
      || [[ "$canonical_deploy_dir" != "${extract_prefix}"* ]]; then
      echo "error: extracted deploy directory is not a safe directory" >&2
      return 1
    fi
  fi

  local syntax_err=""
  if ! syntax_err="$("$BASH_CMD" -n "$staged_ops" 2>&1)"; then
    echo "error: syntax check failed for downloaded ops.sh: ${syntax_err}" >&2
    return 1
  fi

  if [[ -f "$ops_path" && -x "$ops_path" ]] && cmp -s "$ops_path" "$staged_ops"; then
    printf 'unchanged ops script: %s\n' "$ops_path"
  else
    local ops_backup="${ops_path}.bak"
    local had_ops_backup=false
    if [[ -f "$ops_path" ]]; then
      if ! atomic_install_bin "$ops_path" "$ops_backup"; then
        echo "error: failed to back up ${ops_path} to ${ops_backup}" >&2
        return 1
      fi
      had_ops_backup=true
    fi

    if ! atomic_install_bin "$staged_ops" "$ops_path"; then
      echo "error: failed to install new ops script to ${ops_path}" >&2
      return 1
    fi

    if [[ "$had_ops_backup" == true ]]; then
      printf 'upgraded ops script: %s (backup: %s)\n' "$ops_path" "$ops_backup"
    else
      printf 'upgraded ops script: %s\n' "$ops_path"
    fi
  fi

  if [[ -n "$templates_dir" ]]; then
    if ! validate_templates_dir "$templates_dir"; then
      return 1
    fi
    if [[ ! -d "$staged_deploy_dir" || -L "$staged_deploy_dir" ]]; then
      echo "error: extracted deploy directory is missing or not a real directory" >&2
      return 1
    fi
    shopt -s nullglob
    local tpl_files=("${staged_deploy_dir}/"*)
    shopt -u nullglob
    local staged_count=0
    local tpl canonical_tpl
    for tpl in "${tpl_files[@]}"; do
      if [[ ! -f "$tpl" || -L "$tpl" ]]; then
        echo "error: extracted deploy template is not a regular file: '$(basename "$tpl")'" >&2
        return 1
      fi
      if ! canonical_tpl="$(resolve_canonical_path "$tpl")" \
        || [[ "$canonical_tpl" != "${extract_prefix}"* ]]; then
        echo "error: extracted deploy template resolves outside extraction directory: '$(basename "$tpl")'" >&2
        return 1
      fi
      local tpl_name
      tpl_name="$(basename "$tpl")"
      if ! atomic_install_file "$tpl" "${templates_dir}/${tpl_name}" 0644; then
        echo "error: failed to stage template ${tpl_name} into ${templates_dir}" >&2
        return 1
      fi
      staged_count=$((staged_count + 1))
    done
    if (( staged_count == 0 )); then
      echo "error: ops bundle archive contains no deploy templates to stage" >&2
      return 1
    fi
    printf 'staged deploy templates: %s (%d files)\n' "$templates_dir" "$staged_count"
  fi

  return 0
}

is_positive_int_gt() {
  local a="$1"
  local b="$2"
  if (( ${#a} != ${#b} )); then
    (( ${#a} > ${#b} ))
    return
  fi
  local LC_ALL=C
  [[ "$a" > "$b" ]]
}

validate_curl_timeouts() {
  if [[ ! "$CURL_CONNECT_TIMEOUT_VAL" =~ ^[1-9][0-9]*$ ]]; then
    echo "error: invalid CURL_CONNECT_TIMEOUT '${CURL_CONNECT_TIMEOUT_VAL}' (expected positive integer)" >&2
    return 1
  fi
  if [[ ! "$CURL_MAX_TIME_VAL" =~ ^[1-9][0-9]*$ ]]; then
    echo "error: invalid CURL_MAX_TIME '${CURL_MAX_TIME_VAL}' (expected positive integer)" >&2
    return 1
  fi
  if is_positive_int_gt "$CURL_CONNECT_TIMEOUT_VAL" "$CURL_MAX_TIME_VAL"; then
    echo "error: CURL_CONNECT_TIMEOUT (${CURL_CONNECT_TIMEOUT_VAL}) must not exceed CURL_MAX_TIME (${CURL_MAX_TIME_VAL})" >&2
    return 1
  fi
  return 0
}

cmd_upgrade() {
  local version="$1"
  local base_url="$2"
  local no_rollback="$3"
  local with_ops="${4:-false}"
  local ops_path="${5:-}"
  local templates_dir="${6:-}"

  if [[ -z "$version" ]] || [[ "$version" =~ [[:space:]/\\] ]] || [[ "$version" == *".."* ]]; then
    echo "error: invalid version '${version}'" >&2
    return 1
  fi

  if ! validate_curl_timeouts; then
    return 1
  fi

  if [[ "$with_ops" == true ]]; then
    if [[ -z "$ops_path" ]]; then
      ops_path="$(resolve_default_ops_path)"
    fi
    if [[ -n "$templates_dir" ]]; then
      if ! validate_templates_dir "$templates_dir"; then
        return 1
      fi
    fi
  fi

  local listen_addr
  if ! listen_addr="$(resolve_validated_listen_addr)"; then
    return 1
  fi

  local machine arch
  machine="$("$UNAME_CMD" -m)"
  case "$machine" in
    x86_64) arch="amd64" ;;
    aarch64) arch="arm64" ;;
    *)
      echo "error: unsupported architecture: ${machine}" >&2
      return 1
      ;;
  esac

  local bin_name="gitrelay-linux-${arch}"
  if [[ -z "$base_url" ]]; then
    if [[ "$version" == "latest" ]]; then
      base_url="https://github.com/staryxchen/gitrelay/releases/latest/download"
    else
      base_url="https://github.com/staryxchen/gitrelay/releases/download/${version}"
    fi
  else
    base_url="${base_url%/}"
  fi

  local tmp_dir=""
  cleanup_upgrade() {
    if [[ -n "$tmp_dir" ]]; then
      rm -rf "$tmp_dir"
    fi
    release_ops_lock
    trap - RETURN
  }
  trap cleanup_upgrade RETURN

  tmp_dir="$(mktemp -d)"

  if ! "$CURL_CMD" -fsSL --connect-timeout "$CURL_CONNECT_TIMEOUT_VAL" --max-time "$CURL_MAX_TIME_VAL" -o "${tmp_dir}/${bin_name}" "${base_url}/${bin_name}"; then
    echo "error: failed to download ${base_url}/${bin_name}" >&2
    return 1
  fi
  if ! "$CURL_CMD" -fsSL --connect-timeout "$CURL_CONNECT_TIMEOUT_VAL" --max-time "$CURL_MAX_TIME_VAL" -o "${tmp_dir}/SHA256SUMS" "${base_url}/SHA256SUMS"; then
    echo "error: failed to download ${base_url}/SHA256SUMS" >&2
    return 1
  fi

  local checksum_line
  if ! checksum_line="$(awk -v bin="$bin_name" '
    $2 == bin || $2 == "*" bin { line = $0; n++ }
    END { if (n == 1) print line; else exit 1 }
  ' "${tmp_dir}/SHA256SUMS")"; then
    echo "error: SHA256SUMS does not contain a unique entry for ${bin_name}" >&2
    return 1
  fi

  if ! (cd "$tmp_dir" && printf '%s\n' "$checksum_line" | "$SHA256SUM_CMD" -c - >/dev/null 2>&1); then
    echo "error: SHA256 checksum verification failed for ${bin_name}" >&2
    return 1
  fi

  chmod 0755 "${tmp_dir}/${bin_name}"
  local new_version=""
  if ! new_version="$(read_binary_version "${tmp_dir}/${bin_name}" true)"; then
    echo "error: downloaded binary failed --version check: ${new_version}" >&2
    return 1
  fi

  local bin_dir
  bin_dir="$(dirname "$BIN_PATH")"
  mkdir -p "$bin_dir"

  if ! acquire_ops_lock "${BIN_PATH}.ops.lock"; then
    return 1
  fi

  if [[ -f "$BIN_PATH" ]]; then
    local current_version=""
    if current_version="$(read_binary_version "$BIN_PATH")" && [[ "$current_version" == "$new_version" ]]; then
      printf 'unchanged: %s already at %s\n' "$BIN_PATH" "$new_version"
      if [[ "$with_ops" == true ]]; then
        if ! upgrade_ops_bundle "$tmp_dir" "$base_url" "$ops_path" "$templates_dir"; then
          return 1
        fi
        return 0
      fi
      maybe_print_ops_bundle_hint "${tmp_dir}/SHA256SUMS"
      return 0
    fi
  fi

  local preflight_rc=0
  run_gitrelay_check_config "${tmp_dir}/${bin_name}" "$ENV_FILE" false || preflight_rc=$?
  if (( preflight_rc == 2 )); then
    echo "warn: downloaded binary does not support check-config; skipping preflight config validation" >&2
  elif (( preflight_rc != 0 )); then
    echo "error: downloaded binary rejected configuration in ${ENV_FILE}; upgrade aborted before replacing ${BIN_PATH}" >&2
    if [[ -n "$CHECK_CONFIG_ERR" ]]; then
      printf '%s\n' "$CHECK_CONFIG_ERR" >&2
    fi
    return 1
  fi

  local backup_path="${BIN_PATH}.bak"
  local had_backup=false
  if [[ -f "$BIN_PATH" ]]; then
    if ! atomic_install_bin "$BIN_PATH" "$backup_path"; then
      echo "error: failed to back up ${BIN_PATH} to ${backup_path}" >&2
      return 1
    fi
    had_backup=true
  fi

  if ! atomic_install_bin "${tmp_dir}/${bin_name}" "$BIN_PATH"; then
    echo "error: failed to install new binary to ${BIN_PATH}" >&2
    return 1
  fi

  local upgrade_ok=true
  if ! restart_gitrelay_and_wait "$listen_addr" "error: systemctl restart gitrelay failed"; then
    upgrade_ok=false
  fi

  if [[ "$upgrade_ok" == false ]]; then
    if [[ "$no_rollback" == true ]]; then
      echo "error: upgrade verification failed (--no-rollback set; binary left at ${BIN_PATH})" >&2
      return 1
    fi
    if [[ "$had_backup" == true && -f "$backup_path" ]]; then
      echo "warn: upgrade verification failed; rolling back to ${backup_path}" >&2
      if atomic_install_bin "$backup_path" "$BIN_PATH" \
        && restart_gitrelay_and_wait "$listen_addr"; then
        echo "warn: rollback to ${backup_path} succeeded and gitrelay is healthy" >&2
      else
        echo "error: automatic rollback from ${backup_path} failed; manual intervention required" >&2
      fi
    else
      echo "error: upgrade verification failed and no previous binary backup exists" >&2
    fi
    return 1
  fi

  printf 'upgraded: %s (%s)\n' "$BIN_PATH" "$new_version"
  if [[ "$with_ops" == true ]]; then
    if ! upgrade_ops_bundle "$tmp_dir" "$base_url" "$ops_path" "$templates_dir"; then
      return 1
    fi
    return 0
  fi
  maybe_print_ops_bundle_hint "${tmp_dir}/SHA256SUMS"
  return 0
}

cmd_rollback() {
  local backup_path="${BIN_PATH}.bak"

  local listen_addr
  if ! listen_addr="$(resolve_validated_listen_addr)"; then
    return 1
  fi

  local bin_dir
  bin_dir="$(dirname "$BIN_PATH")"
  if [[ ! -d "$bin_dir" ]]; then
    echo "error: backup binary not found or not readable: ${backup_path}" >&2
    return 1
  fi

  cleanup_rollback() {
    release_ops_lock
    trap - RETURN
  }
  trap cleanup_rollback RETURN

  if ! acquire_ops_lock "${BIN_PATH}.ops.lock"; then
    return 1
  fi

  if [[ ! -f "$backup_path" || ! -r "$backup_path" ]]; then
    echo "error: backup binary not found or not readable: ${backup_path}" >&2
    return 1
  fi

  if [[ -x "$backup_path" ]]; then
    local preflight_rc=0
    run_gitrelay_check_config "$backup_path" "$ENV_FILE" false || preflight_rc=$?
    if (( preflight_rc == 2 )); then
      echo "warn: backup binary does not support check-config; skipping preflight config validation" >&2
    elif (( preflight_rc != 0 )); then
      echo "error: backup binary rejected configuration in ${ENV_FILE}; rollback aborted before replacing ${BIN_PATH}" >&2
      if [[ -n "$CHECK_CONFIG_ERR" ]]; then
        printf '%s\n' "$CHECK_CONFIG_ERR" >&2
      fi
      return 1
    fi
  fi

  if ! atomic_install_bin "$backup_path" "$BIN_PATH"; then
    echo "error: failed to restore ${backup_path} to ${BIN_PATH}" >&2
    return 1
  fi

  if ! restart_gitrelay_and_wait "$listen_addr" "error: systemctl restart gitrelay failed during rollback"; then
    return 1
  fi

  local restored_version=""
  if restored_version="$(read_binary_version "$BIN_PATH")"; then
    printf 'rolled back: %s (%s)\n' "$BIN_PATH" "$restored_version"
  else
    printf 'rolled back: %s\n' "$BIN_PATH"
  fi
  return 0
}

validate_push_max_bytes() {
  local val="$1"
  awk -v v="$val" '
    BEGIN {
      if (v !~ /^[0-9]+$/) exit 1
      if (length(v) > 10) exit 1
      n = v + 0
      if (n < 1 || n > 1073741824) exit 1
      exit 0
    }
  '
}

validate_caddy_log_redaction() {
  local mode="${1:-auth}"
  if [[ ! -r "$CADDYFILE_PATH" ]]; then
    echo "error: Caddyfile not readable: ${CADDYFILE_PATH} (pass --skip-caddy-check for non-Caddy proxies)" >&2
    return 1
  fi
  if ! command -v "$CADDY_CMD" >/dev/null 2>&1 && [[ ! -x "$CADDY_CMD" ]]; then
    echo "error: caddy binary not found: ${CADDY_CMD} (pass --skip-caddy-check for non-Caddy proxies)" >&2
    return 1
  fi

  local site_list_out
  if ! site_list_out="$(run_caddyfile_awk "list" "$CADDYFILE_PATH" "$SITE_NAME" "")"; then
    return 1
  fi
  local site_label
  site_label="$(awk 'NR == 1 && sub(/^site:[ \t]+/, "") { print; exit }' <<< "$site_list_out")"
  if [[ -z "$site_label" ]]; then
    echo "error: failed to resolve target site from ${CADDYFILE_PATH}" >&2
    return 1
  fi

  local validate_err
  if ! validate_err="$("$CADDY_CMD" validate --config "$CADDYFILE_PATH" --adapter caddyfile 2>&1)"; then
    echo "error: caddy validate failed for ${CADDYFILE_PATH}:" >&2
    echo "$validate_err" >&2
    return 1
  fi

  local adapted_json
  if ! adapted_json="$("$CADDY_CMD" adapt --config "$CADDYFILE_PATH" --adapter caddyfile 2>&1)"; then
    echo "error: caddy adapt failed for ${CADDYFILE_PATH}:" >&2
    echo "$adapted_json" >&2
    return 1
  fi

  local check_err
  if ! check_err="$(awk -v site_label="$site_label" -v mode="$mode" '
    function skip_ws(    c) {
      while (pos <= src_len) {
        c = substr(src, pos, 1)
        if (c == " " || c == "\t" || c == "\n" || c == "\r") {
          pos++
        } else {
          break
        }
      }
    }
    function parse_string(    out, ch, esc_ch, hex, hex_lc) {
      if (pos > src_len || substr(src, pos, 1) != "\"") {
        parse_err = 1
        return ""
      }
      pos++
      out = ""
      while (pos <= src_len) {
        ch = substr(src, pos, 1)
        pos++
        if (ch == "\"") {
          return out
        }
        if (ch == "\\") {
          if (pos > src_len) {
            parse_err = 1
            return ""
          }
          esc_ch = substr(src, pos, 1)
          pos++
          if (esc_ch == "\"" || esc_ch == "\\" || esc_ch == "/") {
            out = out esc_ch
          } else if (esc_ch == "b") {
            out = out "\b"
          } else if (esc_ch == "f") {
            out = out "\f"
          } else if (esc_ch == "n") {
            out = out "\n"
          } else if (esc_ch == "r") {
            out = out "\r"
          } else if (esc_ch == "t") {
            out = out "\t"
          } else if (esc_ch == "u") {
            if (pos + 3 > src_len) {
              parse_err = 1
              return ""
            }
            hex = substr(src, pos, 4)
            if (hex !~ /^[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]$/) {
              parse_err = 1
              return ""
            }
            pos += 4
            hex_lc = tolower(hex)
            if (hex_lc == "003e") out = out ">"
            else if (hex_lc == "003c") out = out "<"
            else if (hex_lc == "0026") out = out "&"
            else out = out "\\u" hex
          } else {
            parse_err = 1
            return ""
          }
        } else {
          out = out ch
        }
      }
      parse_err = 1
      return ""
    }
    function parse_number(    start_pos, ch) {
      start_pos = pos
      if (pos <= src_len && substr(src, pos, 1) == "-") pos++
      if (pos > src_len || substr(src, pos, 1) !~ /^[0-9]$/) {
        parse_err = 1
        return ""
      }
      if (substr(src, pos, 1) == "0") {
        pos++
      } else {
        while (pos <= src_len && substr(src, pos, 1) ~ /^[0-9]$/) pos++
      }
      if (pos <= src_len && substr(src, pos, 1) == ".") {
        pos++
        if (pos > src_len || substr(src, pos, 1) !~ /^[0-9]$/) {
          parse_err = 1
          return ""
        }
        while (pos <= src_len && substr(src, pos, 1) ~ /^[0-9]$/) pos++
      }
      if (pos <= src_len) {
        ch = substr(src, pos, 1)
        if (ch == "e" || ch == "E") {
          pos++
          if (pos <= src_len) {
            ch = substr(src, pos, 1)
            if (ch == "+" || ch == "-") pos++
          }
          if (pos > src_len || substr(src, pos, 1) !~ /^[0-9]$/) {
            parse_err = 1
            return ""
          }
          while (pos <= src_len && substr(src, pos, 1) ~ /^[0-9]$/) pos++
        }
      }
      return substr(src, start_pos, pos - start_pos)
    }
    function record_primitive(depth, vtype, val,    srv, host_lc, cnt) {
      if (depth == 6 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers" && key_stack[5] == "logs") {
        srv = key_stack[4]
        if (key_stack[6] == "log_credentials" && vtype == "bool") {
          srv_log_creds[srv] = val
        } else if (key_stack[6] == "default_logger_name" && vtype == "string") {
          srv_default_logger[srv] = val
        }
      } else if (depth == 7 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers" && key_stack[5] == "logs" && key_stack[6] == "logger_names") {
        srv = key_stack[4]
        host_lc = tolower(key_stack[7])
        if (vtype == "string" && val != "") {
          cnt = host_logger_cnt[srv, host_lc] + 1
          host_logger_cnt[srv, host_lc] = cnt
          host_loggers[srv, host_lc, cnt] = val
        } else {
          host_logger_invalid[srv, host_lc] = 1
        }
      } else if (depth == 8 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers" && key_stack[5] == "logs" && key_stack[6] == "logger_names" && key_stack[8] == "[]") {
        srv = key_stack[4]
        host_lc = tolower(key_stack[7])
        if (vtype == "string" && val != "") {
          cnt = host_logger_cnt[srv, host_lc] + 1
          host_logger_cnt[srv, host_lc] = cnt
          host_loggers[srv, host_lc, cnt] = val
        } else {
          host_logger_invalid[srv, host_lc] = 1
        }
      } else if (depth == 5 && key_stack[1] == "logging" && key_stack[2] == "logs" && key_stack[4] == "encoder" && key_stack[5] == "format") {
        if (vtype == "string") {
          log_format[key_stack[3]] = val
        }
      } else if (depth == 7 && key_stack[1] == "logging" && key_stack[2] == "logs" && key_stack[4] == "encoder" && key_stack[5] == "fields" && key_stack[7] == "filter") {
        if (vtype == "string") {
          log_field_filter[key_stack[3], key_stack[6]] = val
        }
      } else if (depth == 10 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers" && key_stack[5] == "routes" && key_stack[6] == "[]" && key_stack[7] == "match" && key_stack[8] == "[]" && key_stack[9] == "host" && key_stack[10] == "[]") {
        if (vtype == "string" && val != "") {
          srv_route_host[key_stack[4], tolower(val)] = 1
          srv_has_route_hosts[key_stack[4]] = 1
        }
      }
    }
    function parse_object(depth,    k, ch, srv, host_lc) {
      pos++ # skip "{"
      skip_ws()
      if (pos <= src_len && substr(src, pos, 1) == "}") {
        pos++
        return
      }
      while (pos <= src_len) {
        skip_ws()
        k = parse_string()
        if (parse_err) return
        skip_ws()
        if (pos > src_len || substr(src, pos, 1) != ":") {
          parse_err = 1
          return
        }
        pos++
        key_stack[depth + 1] = k
        if (depth == 3 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers") {
          servers[k] = 1
        } else if (depth == 2 && key_stack[1] == "logging" && key_stack[2] == "logs") {
          log_exists[k] = 1
        } else if (depth == 6 && key_stack[1] == "apps" && key_stack[2] == "http" && key_stack[3] == "servers" && key_stack[5] == "logs" && key_stack[6] == "logger_names") {
          srv = key_stack[4]
          host_lc = tolower(k)
          has_logger_name[srv, host_lc] = 1
        }
        parse_value(depth + 1)
        if (parse_err) return
        skip_ws()
        if (pos > src_len) {
          parse_err = 1
          return
        }
        ch = substr(src, pos, 1)
        if (ch == ",") {
          pos++
          continue
        }
        if (ch == "}") {
          pos++
          return
        }
        parse_err = 1
        return
      }
      parse_err = 1
    }
    function parse_array(depth,    ch) {
      pos++ # skip "["
      skip_ws()
      if (pos <= src_len && substr(src, pos, 1) == "]") {
        pos++
        return
      }
      while (pos <= src_len) {
        key_stack[depth + 1] = "[]"
        parse_value(depth + 1)
        if (parse_err) return
        skip_ws()
        if (pos > src_len) {
          parse_err = 1
          return
        }
        ch = substr(src, pos, 1)
        if (ch == ",") {
          pos++
          continue
        }
        if (ch == "]") {
          pos++
          return
        }
        parse_err = 1
        return
      }
      parse_err = 1
    }
    function parse_value(depth,    ch, v) {
      skip_ws()
      if (pos > src_len) {
        parse_err = 1
        return
      }
      ch = substr(src, pos, 1)
      if (ch == "{") {
        parse_object(depth)
      } else if (ch == "[") {
        parse_array(depth)
      } else if (ch == "\"") {
        v = parse_string()
        if (!parse_err) record_primitive(depth, "string", v)
      } else if (substr(src, pos, 4) == "true") {
        pos += 4
        record_primitive(depth, "bool", "true")
      } else if (substr(src, pos, 5) == "false") {
        pos += 5
        record_primitive(depth, "bool", "false")
      } else if (substr(src, pos, 4) == "null") {
        pos += 4
        record_primitive(depth, "null", "null")
      } else if (ch == "-" || ch ~ /^[0-9]$/) {
        v = parse_number()
        if (!parse_err) record_primitive(depth, "number", v)
      } else {
        parse_err = 1
      }
    }
    function normalize_host_candidates(raw_tok, out,    s, slash_idx, rb_idx, col_idx) {
      s = tolower(raw_tok)
      sub(/^https?:\/\//, "", s)
      slash_idx = index(s, "/")
      if (slash_idx > 0) s = substr(s, 1, slash_idx - 1)
      if (s == "") return 0
      out[1] = s
      if (substr(s, 1, 1) == "[") {
        rb_idx = index(s, "]")
        if (rb_idx > 2 && rb_idx < length(s) && substr(s, rb_idx + 1, 1) == ":") {
          out[2] = substr(s, 2, rb_idx - 2)
          return 2
        }
        return 1
      }
      col_idx = index(s, ":")
      if (col_idx > 1) {
        out[2] = substr(s, 1, col_idx - 1)
        return 2
      }
      return 1
    }
    function validate_logger(lname, host_display,    i, missing) {
      if (!(lname in log_exists)) {
        print "Caddy logger `" lname "` for site `" host_display "` is not defined under logging.logs"
        return 0
      }
      if (log_format[lname] != "filter") {
        print "Caddy logger `" lname "` for site `" host_display "` is missing a log `format filter` encoder (see deploy/gitrelay.caddy)"
        return 0
      }
      missing = ""
      for (i = 1; i <= req_count; i++) {
        if (log_field_filter[lname, req[i]] != "delete") {
          missing = (missing == "" ? req[i] : missing ", " req[i])
        }
      }
      if (missing != "") {
        print "Caddy log filter `" lname "` for site `" host_display "` does not delete required fields: " missing
        return 0
      }
      return 1
    }
    {
      src = src $0 "\n"
    }
    END {
      src_len = length(src)
      pos = 1
      parse_err = 0
      parse_value(0)
      skip_ws()
      if (parse_err || pos <= src_len) {
        print "invalid JSON from caddy adapt"
        exit 1
      }

      if (mode == "lfs") {
        req_count = 1
        req[1] = "request>uri"
      } else {
        req_count = 4
        req[1] = "request>headers>Authorization"
        req[2] = "request>headers>Cookie"
        req[3] = "request>headers>Proxy-Authorization"
        req[4] = "resp_headers>Set-Cookie"
      }

      tmp_label = site_label
      gsub(/,/, " ", tmp_label)
      n_toks = split(tmp_label, toks, /[ \t]+/)
      host_count = 0
      for (i = 1; i <= n_toks; i++) {
        if (toks[i] == "") continue
        host_count++
        hosts[host_count] = toks[i]
      }
      if (host_count == 0) {
        print "unable to extract target hostname from site `" site_label "`"
        exit 1
      }

      for (hi = 1; hi <= host_count; hi++) {
        raw_host = hosts[hi]
        n_cand = normalize_host_candidates(raw_host, cand)
        if (n_cand == 0) {
          print "unable to normalize target hostname `" raw_host "`"
          exit 1
        }
        display_host = cand[1]

        explicit_found = 0
        for (srv in servers) {
          matched_key = ""
          for (ci = 1; ci <= n_cand; ci++) {
            if ((srv SUBSEP cand[ci]) in has_logger_name) {
              matched_key = cand[ci]
              break
            }
          }
          if (matched_key == "") continue
          explicit_found = 1
          if (srv_log_creds[srv] == "true") {
            print "Caddy server `" srv "` for site `" display_host "` enables log_credentials=true; disable it first"
            exit 1
          }
          if ((srv SUBSEP matched_key) in host_logger_invalid) {
            print "Caddy server `" srv "` has invalid logger mapping for site `" display_host "`"
            exit 1
          }
          cnt = host_logger_cnt[srv, matched_key] + 0
          if (cnt == 0) {
            print "Caddy server `" srv "` maps site `" display_host "` to no logger"
            exit 1
          }
          for (li = 1; li <= cnt; li++) {
            lname = host_loggers[srv, matched_key, li]
            if (!validate_logger(lname, display_host)) exit 1
          }
        }

        if (!explicit_found) {
          route_matched_any = 0
          for (srv in servers) {
            for (ci = 1; ci <= n_cand; ci++) {
              if ((srv SUBSEP cand[ci]) in srv_route_host) {
                route_matched_any = 1
                break
              }
            }
          }
          fallback_found = 0
          for (srv in servers) {
            if (route_matched_any) {
              srv_matches_host = 0
              for (ci = 1; ci <= n_cand; ci++) {
                if ((srv SUBSEP cand[ci]) in srv_route_host) {
                  srv_matches_host = 1
                  break
                }
              }
              if (!srv_matches_host) continue
            }
            if (srv_log_creds[srv] == "true") {
              print "Caddy server `" srv "` for site `" display_host "` enables log_credentials=true; disable it first"
              exit 1
            }
            if (srv_default_logger[srv] != "") {
              fallback_found = 1
              if (!validate_logger(srv_default_logger[srv], display_host)) exit 1
            }
          }
          if (!fallback_found) {
            print "target site `" display_host "` has no mapped logger in apps.http.servers.*.logs.logger_names or default_logger_name"
            exit 1
          }
        }
      }

      exit 0
    }
  ' <<< "$adapted_json")"; then
    echo "error: Caddy log redaction check failed: ${check_err}" >&2
    return 1
  fi
  return 0
}

update_env_file_keys() {
  local src_file="$1"
  local kv_spec="$2"
  awk -v kv_spec="$kv_spec" "${AWK_ENV_HELPERS}"'
    BEGIN {
      n_updates = split(kv_spec, pairs, "\n")
      u_count = 0
      for (i = 1; i <= n_updates; i++) {
        if (pairs[i] == "") continue
        eq = index(pairs[i], "=")
        if (eq <= 1) continue
        u_count++
        ukey[u_count] = substr(pairs[i], 1, eq - 1)
        uval[u_count] = substr(pairs[i], eq + 1)
        is_target[ukey[u_count]] = u_count
        last_line[ukey[u_count]] = 0
      }
    }
    {
      lines[NR] = $0
      if (parse_env_kv($0, kv) && kv["key"] in is_target) {
        line_key[NR] = kv["key"]
        last_line[kv["key"]] = NR
      }
    }
    END {
      for (i = 1; i <= NR; i++) {
        if (i in line_key) {
          k = line_key[i]
          if (last_line[k] == i) {
            idx = is_target[k]
            print k "=" uval[idx]
          }
        } else {
          print lines[i]
        }
      }
      for (i = 1; i <= u_count; i++) {
        k = ukey[i]
        if (last_line[k] == 0) {
          print k "=" uval[i]
        }
      }
    }
  ' "$src_file"
}

STARTUP_LOG_STARTED_LINE=""

fetch_startup_log_started_line() {
  local since_ts="${1:-}"
  STARTUP_LOG_STARTED_LINE=""

  if ! command -v "$JOURNALCTL_CMD" >/dev/null 2>&1 && [[ ! -x "$JOURNALCTL_CMD" ]]; then
    printf '[WARN] journalctl command not found; skipped startup log verification\n'
    return 1
  fi

  local j_args=(-u gitrelay -n 50 --no-pager -o cat)
  if [[ -n "$since_ts" ]]; then
    j_args+=(--since "$since_ts")
  fi

  local j_out=""
  local started_line=""
  local attempt
  for attempt in 1 2 3 4 5; do
    if ! j_out="$("$JOURNALCTL_CMD" "${j_args[@]}" 2>/dev/null)"; then
      printf '[WARN] failed to read journalctl; skipped startup log verification\n'
      return 1
    fi
    started_line="$(grep '"msg":"service started"' <<< "$j_out" | tail -n 1 || true)"
    if [[ -n "$started_line" ]]; then
      break
    fi
    if (( attempt < 5 )) && [[ "$HC_INTERVAL" != "0" ]]; then
      sleep 0.2
    fi
  done

  if [[ -z "$started_line" ]]; then
    printf '[WARN] no "service started" entry found in recent journalctl output\n'
    return 1
  fi

  STARTUP_LOG_STARTED_LINE="$started_line"
  return 0
}

with_env_file_lock() {
  local callback="$1"
  shift

  local env_dir
  env_dir="$(dirname "$ENV_FILE")"
  mkdir -p "$env_dir"

  if [[ -e "$ENV_FILE" && ( ! -r "$ENV_FILE" || ! -w "$ENV_FILE" ) ]]; then
    echo "error: env file must be readable and writable: ${ENV_FILE}" >&2
    return 1
  fi

  local tmp_env=""
  local src_empty=""
  local backup_env=""
  cleanup_env_file_lock() {
    rm -f "${tmp_env:-}" "${src_empty:-}" "${backup_env:-}"
    release_ops_lock
    trap - RETURN EXIT
  }
  trap cleanup_env_file_lock RETURN EXIT

  if ! acquire_ops_lock "${ENV_FILE}.ops.lock"; then
    return 1
  fi

  "$callback" "$@"
}

apply_env_update_with_rollback() {
  local change_label="$1"
  local listen_addr="$2"
  local kv_spec="$3"
  local verify_fn="$4"
  shift 4

  local had_env_file=false
  tmp_env="$(mktemp "${ENV_FILE}.tmp.XXXXXX")" || return 1
  if [[ -f "$ENV_FILE" ]]; then
    had_env_file=true
    backup_env="$(mktemp "${ENV_FILE}.bak.XXXXXX")" || return 1
    cp -p "$ENV_FILE" "$backup_env" || return 1
    chown --reference="$ENV_FILE" "$backup_env" 2>/dev/null || true
    update_env_file_keys "$ENV_FILE" "$kv_spec" > "$tmp_env" || return 1
    chmod --reference="$ENV_FILE" "$tmp_env" 2>/dev/null || chmod 0644 "$tmp_env" || return 1
    chown --reference="$ENV_FILE" "$tmp_env" 2>/dev/null || true
  else
    src_empty="$(mktemp)" || return 1
    update_env_file_keys "$src_empty" "$kv_spec" > "$tmp_env" || return 1
    chmod 0644 "$tmp_env" || return 1
  fi

  if [[ -x "$BIN_PATH" ]]; then
    local preflight_rc=0
    run_gitrelay_check_config "$BIN_PATH" "$tmp_env" true || preflight_rc=$?
    if (( preflight_rc == 2 )); then
      echo "warn: ${BIN_PATH} does not support check-config; skipping preflight config validation" >&2
    elif (( preflight_rc != 0 )); then
      echo "error: preflight config validation failed for ${change_label} change; ${ENV_FILE} was not modified" >&2
      if [[ -n "$CHECK_CONFIG_ERR" ]]; then
        printf '%s\n' "${CHECK_CONFIG_ERR//"${tmp_env}"/"${ENV_FILE}"}" >&2
      fi
      return 1
    fi
  fi

  mv -f "$tmp_env" "$ENV_FILE" || return 1
  tmp_env=""

  local restart_since
  restart_since="$(date -u '+%Y-%m-%d %H:%M:%S UTC')"

  local update_ok=true
  if ! restart_gitrelay_and_wait "$listen_addr" "error: systemctl restart gitrelay failed"; then
    update_ok=false
  elif ! "$verify_fn" "$restart_since" "$@"; then
    update_ok=false
  fi

  if [[ "$update_ok" == false ]]; then
    echo "warn: ${change_label} change failed; rolling back ${ENV_FILE}" >&2
    local restored=false
    if [[ "$had_env_file" == true ]]; then
      if mv -f "$backup_env" "$ENV_FILE"; then
        backup_env=""
        restored=true
      fi
    else
      if rm -f "$ENV_FILE"; then
        restored=true
      fi
    fi
    if [[ "$restored" == true ]] \
      && restart_gitrelay_and_wait "$listen_addr"; then
      echo "warn: rolled back ${ENV_FILE} and gitrelay is healthy" >&2
    else
      echo "error: failed to roll back ${ENV_FILE} and recover gitrelay; manual intervention required" >&2
    fi
    return 1
  fi

  return 0
}

verify_startup_log_flags() {
  local since_ts="$1"
  local modified_csv="$2"
  local exp_pmax="$3"
  shift 3
  local exp_vals=("$@")

  if ! fetch_startup_log_started_line "$since_ts"; then
    return 0
  fi
  local started_line="$STARTUP_LOG_STARTED_LINE"

  local mismatches=""
  local verified=""
  local i log_key exp_val def_val cli_name
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    cli_name="${FEATURE_CLI_NAMES[$i]}"
    log_key="${FEATURE_LOG_KEYS[$i]}"
    def_val="${FEATURE_DEFAULTS[$i]}"
    exp_val="${exp_vals[$i]}"

    if [[ "$started_line" == *"\"${log_key}\":"* ]]; then
      if [[ "$started_line" != *"\"${log_key}\":${exp_val}"* ]]; then
        mismatches="${mismatches} ${log_key}(expected=${exp_val})"
      else
        verified="${verified:+${verified} }${log_key}=${exp_val}"
      fi
    elif [[ "$modified_csv" == *"|${cli_name}|"* || "$exp_val" != "$def_val" ]]; then
      mismatches="${mismatches} ${log_key}(expected=${exp_val})"
    fi
  done

  if [[ -n "$exp_pmax" ]]; then
    local running_pmax=""
    if running_pmax="$(extract_startup_log_uint "$started_line" "git_push_max_bytes")"; then
      if [[ "$running_pmax" != "$exp_pmax" ]]; then
        mismatches="${mismatches} git_push_max_bytes(expected=${exp_pmax})"
      fi
    fi
  fi

  if [[ -n "$mismatches" ]]; then
    echo "error: startup log flags do not match expected state:${mismatches}" >&2
    return 1
  fi

  printf '[OK] startup log verified: %s\n' "$verified"
  return 0
}

cmd_feature_list() {
  if [[ -e "$ENV_FILE" && ! -r "$ENV_FILE" ]]; then
    echo "error: env file not readable: ${ENV_FILE}" >&2
    return 1
  fi

  load_env_feature_state "$ENV_FILE"

  local i
  for (( i = 0; i < ${#FEATURE_ENV_KEYS[@]}; i++ )); do
    if [[ "${ENV_FEAT_SEENS[$i]}" == "1" ]]; then
      printf '%s=%s\n' "${FEATURE_ENV_KEYS[$i]}" "${ENV_FEAT_VALS[$i]}"
    else
      printf '%s=%s (default)\n' "${FEATURE_ENV_KEYS[$i]}" "${ENV_FEAT_VALS[$i]}"
    fi
    if [[ "${FEATURE_ENV_KEYS[$i]}" == "ENABLE_PUSH" ]]; then
      if [[ "$ENV_PMAX_SEEN" == "1" ]]; then
        printf 'GIT_PUSH_MAX_BYTES=%s\n' "$ENV_PMAX_VAL"
      else
        printf 'GIT_PUSH_MAX_BYTES=%s (default)\n' "$ENV_PMAX_VAL"
      fi
    fi
  done
  return 0
}

cmd_feature_modify() {
  local action="$1"
  local feature_name="$2"
  local push_max_bytes="$3"
  local with_auth_passthrough="$4"
  local skip_caddy_check="$5"

  local target_idx=""
  if ! target_idx="$(feature_index_by_name "$feature_name")"; then
    echo "error: unknown feature '${feature_name}' (expected: $(feature_names_csv))" >&2
    return 1
  fi
  local target_key="${FEATURE_ENV_KEYS[$target_idx]}"
  local caddy_profile="${FEATURE_CADDY_PROFILES[$target_idx]}"

  if [[ -n "$push_max_bytes" ]]; then
    if [[ "$action" != "enable" || "$feature_name" != "push" ]]; then
      echo "error: --push-max-bytes is only valid with 'feature enable push'" >&2
      return 1
    fi
    if ! validate_push_max_bytes "$push_max_bytes"; then
      echo "error: --push-max-bytes must be an integer from 1 to 1073741824, got '${push_max_bytes}'" >&2
      return 1
    fi
  fi

  if [[ "$with_auth_passthrough" == true ]] && [[ "$action" != "enable" || "$feature_name" != "push" ]]; then
    echo "error: --with-auth-passthrough is only valid with 'feature enable push'" >&2
    return 1
  fi

  local listen_addr
  if ! listen_addr="$(resolve_validated_listen_addr)"; then
    return 1
  fi

  if [[ "$action" == "enable" && "$caddy_profile" != "none" && "$skip_caddy_check" == false ]]; then
    if ! validate_caddy_log_redaction "$caddy_profile"; then
      return 1
    fi
  fi

  with_env_file_lock _cmd_feature_modify_locked \
    "$action" "$feature_name" "$target_idx" "$target_key" "$push_max_bytes" "$with_auth_passthrough" "$listen_addr"
}

_cmd_feature_modify_locked() {
  local action="$1"
  local feature_name="$2"
  local target_idx="$3"
  local target_key="$4"
  local push_max_bytes="$5"
  local with_auth_passthrough="$6"
  local listen_addr="$7"

  load_env_feature_state "$ENV_FILE"
  local cur_vals=("${ENV_FEAT_VALS[@]}")
  local exp_vals=("${ENV_FEAT_VALS[@]}")
  local cur_pmax="$ENV_PMAX_VAL"

  local auth_idx push_idx
  auth_idx="$(feature_index_by_name "auth-passthrough")"
  push_idx="$(feature_index_by_name "push")"

  local target_val="false"
  if [[ "$action" == "enable" ]]; then
    target_val="true"
  fi

  if [[ "$action" == "enable" && "$feature_name" == "push" ]]; then
    if [[ "${cur_vals[$auth_idx]}" != "true" && "$with_auth_passthrough" == false ]]; then
      echo "error: enabling push requires ENABLE_AUTH_PASSTHROUGH=true; enable auth-passthrough first or pass --with-auth-passthrough" >&2
      return 1
    fi
  fi

  if [[ "$action" == "disable" && "$feature_name" == "auth-passthrough" ]]; then
    if [[ "${cur_vals[$push_idx]}" == "true" ]]; then
      echo "error: cannot disable auth-passthrough while ENABLE_PUSH=true; disable push first" >&2
      return 1
    fi
  fi

  local kv_spec=""
  local modified_csv=""
  if [[ "$action" == "enable" && "$feature_name" == "push" && "$with_auth_passthrough" == true ]]; then
    kv_spec="ENABLE_AUTH_PASSTHROUGH=true"$'\n'"ENABLE_PUSH=true"
    exp_vals[auth_idx]="true"
    exp_vals[push_idx]="true"
    modified_csv="|auth-passthrough|push|"
  else
    kv_spec="${target_key}=${target_val}"
    exp_vals[target_idx]="$target_val"
    modified_csv="|${feature_name}|"
  fi

  local exp_pmax=""
  if [[ -n "$push_max_bytes" ]]; then
    kv_spec="${kv_spec}"$'\n'"GIT_PUSH_MAX_BYTES=${push_max_bytes}"
    exp_pmax="$push_max_bytes"
  elif validate_push_max_bytes "$cur_pmax"; then
    exp_pmax="$cur_pmax"
  fi

  local flags_unchanged=true
  local i
  for (( i = 0; i < ${#FEATURE_CLI_NAMES[@]}; i++ )); do
    if [[ "${exp_vals[$i]}" != "${cur_vals[$i]}" ]]; then
      flags_unchanged=false
      break
    fi
  done

  if [[ "$flags_unchanged" == true ]] \
    && [[ -z "$push_max_bytes" || "$push_max_bytes" == "$cur_pmax" ]]; then
    if "$SYSTEMCTL_CMD" is-active --quiet gitrelay 2>/dev/null; then
      local startup_log_line="" feat_drift=""
      startup_log_line="$(read_latest_startup_log_line)"
      if [[ -n "$startup_log_line" ]]; then
        feat_drift="$(check_feature_runtime_drift "$startup_log_line")"
        if [[ -n "$feat_drift" ]]; then
          if [[ -x "$BIN_PATH" ]]; then
            local preflight_rc=0
            run_gitrelay_check_config "$BIN_PATH" "$ENV_FILE" false || preflight_rc=$?
            if (( preflight_rc == 2 )); then
              echo "warn: ${BIN_PATH} does not support check-config; skipping preflight config validation" >&2
            elif (( preflight_rc != 0 )); then
              echo "error: preflight config validation failed; refusing to restart gitrelay for drift reconciliation" >&2
              if [[ -n "$CHECK_CONFIG_ERR" ]]; then
                printf '%s\n' "$CHECK_CONFIG_ERR" >&2
              fi
              return 1
            fi
          fi
          local restart_since
          restart_since="$(date -u '+%Y-%m-%d %H:%M:%S UTC')"
          restart_gitrelay_and_wait "$listen_addr" "error: systemctl restart gitrelay failed" || return 1
          verify_startup_log_flags "$restart_since" "$modified_csv" "$exp_pmax" "${exp_vals[@]}" || return 1
          printf 'reconciled: %s (%s)\n' "$feature_name" "$ENV_FILE"
          return 0
        fi
      fi
    fi
    if [[ "$action" == "enable" ]]; then
      printf 'unchanged: %s already enabled (%s)\n' "$feature_name" "$ENV_FILE"
    else
      printf 'unchanged: %s already disabled (%s)\n' "$feature_name" "$ENV_FILE"
    fi
    return 0
  fi

  apply_env_update_with_rollback "feature" "$listen_addr" "$kv_spec" \
    verify_startup_log_flags "$modified_csv" "$exp_pmax" "${exp_vals[@]}" || return 1

  if [[ "$action" == "enable" ]]; then
    printf 'enabled: %s (%s)\n' "$feature_name" "$ENV_FILE"
  else
    printf 'disabled: %s (%s)\n' "$feature_name" "$ENV_FILE"
  fi
  return 0
}

verify_startup_log_policy_flags() {
  local since_ts="$1"
  local exp_allowlist="$2"
  local exp_blocklist="$3"
  local exp_allow_sha="${4:-}"
  local exp_block_sha="${5:-}"

  if ! fetch_startup_log_started_line "$since_ts"; then
    return 0
  fi
  local started_line="$STARTUP_LOG_STARTED_LINE"

  local mismatches=""
  if [[ "$started_line" != *"\"repo_allowlist_enabled\":${exp_allowlist}"* ]]; then
    mismatches="${mismatches} repo_allowlist_enabled(expected=${exp_allowlist})"
  fi
  if [[ "$started_line" != *"\"repo_blocklist_enabled\":${exp_blocklist}"* ]]; then
    mismatches="${mismatches} repo_blocklist_enabled(expected=${exp_blocklist})"
  fi

  local running_sha=""
  if [[ -n "$exp_allow_sha" ]] && running_sha="$(extract_startup_log_string "$started_line" "repo_allowlist_sha256")"; then
    if [[ "$running_sha" != "$exp_allow_sha" ]]; then
      mismatches="${mismatches} repo_allowlist_sha256(expected=${exp_allow_sha})"
    fi
  fi
  if [[ -n "$exp_block_sha" ]] && running_sha="$(extract_startup_log_string "$started_line" "repo_blocklist_sha256")"; then
    if [[ "$running_sha" != "$exp_block_sha" ]]; then
      mismatches="${mismatches} repo_blocklist_sha256(expected=${exp_block_sha})"
    fi
  fi

  if [[ -n "$mismatches" ]]; then
    echo "error: startup log policy flags do not match expected state:${mismatches}" >&2
    return 1
  fi

  printf '[OK] startup log verified: repo_allowlist_enabled=%s repo_blocklist_enabled=%s\n' "$exp_allowlist" "$exp_blocklist"
  return 0
}

cmd_policy_list() {
  if [[ -e "$ENV_FILE" && ! -r "$ENV_FILE" ]]; then
    echo "error: env file not readable: ${ENV_FILE}" >&2
    return 1
  fi

  load_env_repo_policy_raw "$ENV_FILE"

  local allow_parsed block_parsed allow_st allow_val block_st block_val
  allow_parsed="$(parse_repo_policy_list_csv "$ENV_ALLOW_REPOS_RAW")"
  block_parsed="$(parse_repo_policy_list_csv "$ENV_BLOCK_REPOS_RAW")"
  IFS=$'\t' read -r allow_st allow_val <<< "$allow_parsed"
  IFS=$'\t' read -r block_st block_val <<< "$block_parsed"

  if [[ "$allow_st" == "ok" ]]; then
    printf 'ALLOWED_REPOS=%s\n' "${allow_val:-(empty)}"
  else
    printf 'ALLOWED_REPOS=%s (invalid: %s)\n' "$ENV_ALLOW_REPOS_RAW" "$allow_val"
  fi
  if [[ "$block_st" == "ok" ]]; then
    printf 'BLOCKED_REPOS=%s\n' "${block_val:-(empty)}"
  else
    printf 'BLOCKED_REPOS=%s (invalid: %s)\n' "$ENV_BLOCK_REPOS_RAW" "$block_val"
  fi
  if [[ "$allow_st" == "ok" && "$block_st" == "ok" ]]; then
    local analysis first_line _kind policy_mode=""
    analysis="$(analyze_repo_policy_csv "$allow_val" "$block_val")"
    first_line="${analysis%%$'\n'*}"
    IFS=$'\t' read -r _kind policy_mode <<< "$first_line"
    printf 'REPO_POLICY_MODE=%s\n' "$policy_mode"
    print_repo_policy_warnings "$analysis"
  else
    printf 'REPO_POLICY_MODE=invalid\n'
  fi
  return 0
}

cmd_policy_modify() {
  local list_kind="$1"   # allow | block
  local action="$2"      # add | remove | clear
  local raw_rule="${3:-}"

  local target_key="ALLOWED_REPOS"
  if [[ "$list_kind" == "block" ]]; then
    target_key="BLOCKED_REPOS"
  fi

  local norm_rule=""
  if [[ "$action" == "add" || "$action" == "remove" ]]; then
    if ! norm_rule="$(validate_and_normalize_repo_rule "$raw_rule")"; then
      echo "error: invalid repository rule '${raw_rule}': expected owner/repo or owner/*" >&2
      return 1
    fi
  fi

  local listen_addr
  if ! listen_addr="$(resolve_validated_listen_addr)"; then
    return 1
  fi

  with_env_file_lock _cmd_policy_modify_locked \
    "$list_kind" "$action" "$target_key" "$norm_rule" "$listen_addr"
}

_cmd_policy_modify_locked() {
  local list_kind="$1"
  local action="$2"
  local target_key="$3"
  local norm_rule="$4"
  local listen_addr="$5"

  load_env_repo_policy_raw "$ENV_FILE"

  local target_raw other_raw
  if [[ "$list_kind" == "allow" ]]; then
    target_raw="$ENV_ALLOW_REPOS_RAW"
    other_raw="$ENV_BLOCK_REPOS_RAW"
  else
    target_raw="$ENV_BLOCK_REPOS_RAW"
    other_raw="$ENV_ALLOW_REPOS_RAW"
  fi

  local target_parsed target_st target_val
  target_parsed="$(parse_repo_policy_list_csv "$target_raw")"
  IFS=$'\t' read -r target_st target_val <<< "$target_parsed"

  local new_val=""
  local changed=false
  local unchanged_msg=""
  if [[ "$action" == "clear" ]]; then
    if [[ "$target_st" == "ok" && -z "$target_val" ]]; then
      unchanged_msg="unchanged: ${target_key} already empty (${ENV_FILE})"
    else
      new_val=""
      changed=true
    fi
  else
    if [[ "$target_st" != "ok" ]]; then
      echo "error: ${target_key} in ${ENV_FILE} contains invalid rule '${target_val}'; fix it or run 'ops.sh policy ${list_kind}-clear' first" >&2
      return 1
    fi
    local mod_res mod_flag
    mod_res="$(LC_ALL=C REPO_LIST="$target_val" REPO_RULE="$norm_rule" REPO_ACTION="$action" awk '
      BEGIN {
        n = split(ENVIRON["REPO_LIST"], parts, ",")
        rule = ENVIRON["REPO_RULE"]
        act = ENVIRON["REPO_ACTION"]
        found = 0
        cnt = 0
        for (i = 1; i <= n; i++) {
          if (parts[i] == "") continue
          if (parts[i] == rule) {
            found = 1
            if (act == "remove") continue
          }
          cnt++
          out[cnt] = parts[i]
        }
        if (act == "add") {
          if (found) {
            printf "unchanged\t%s\n", ENVIRON["REPO_LIST"]
            exit 0
          }
          cnt++
          out[cnt] = rule
        } else if (act == "remove") {
          if (!found) {
            printf "unchanged\t%s\n", ENVIRON["REPO_LIST"]
            exit 0
          }
        }
        joined = ""
        for (i = 1; i <= cnt; i++) {
          joined = (joined == "" ? out[i] : joined "," out[i])
        }
        printf "changed\t%s\n", joined
      }
    ')"
    IFS=$'\t' read -r mod_flag new_val <<< "$mod_res"
    if [[ "$mod_flag" == "unchanged" ]]; then
      if [[ "$action" == "add" ]]; then
        unchanged_msg="unchanged: ${norm_rule} already in ${target_key} (${ENV_FILE})"
      else
        unchanged_msg="unchanged: ${norm_rule} not in ${target_key} (${ENV_FILE})"
      fi
    else
      changed=true
    fi
  fi

  local other_parsed other_st other_val
  other_parsed="$(parse_repo_policy_list_csv "$other_raw")"
  IFS=$'\t' read -r other_st other_val <<< "$other_parsed"

  local final_target_val="$new_val"
  if [[ "$changed" != true ]]; then
    final_target_val="$target_val"
  fi

  local target_enabled="false"
  if [[ -n "$final_target_val" ]]; then
    target_enabled="true"
  fi
  local other_enabled="false"
  if [[ "$other_st" == "ok" && -n "$other_val" ]]; then
    other_enabled="true"
  fi

  local exp_allowlist="$other_enabled"
  local exp_blocklist="$target_enabled"
  local final_allow_val="$other_val"
  local final_block_val="$final_target_val"
  local allow_sha_ok="$other_st"
  local block_sha_ok="ok"
  if [[ "$list_kind" == "allow" ]]; then
    exp_allowlist="$target_enabled"
    exp_blocklist="$other_enabled"
    final_allow_val="$final_target_val"
    final_block_val="$other_val"
    allow_sha_ok="ok"
    block_sha_ok="$other_st"
  fi

  local exp_allow_sha="" exp_block_sha=""
  if [[ "$allow_sha_ok" == "ok" ]]; then
    exp_allow_sha="$(compute_repo_policy_sha256 "$final_allow_val" || true)"
  fi
  if [[ "$block_sha_ok" == "ok" ]]; then
    exp_block_sha="$(compute_repo_policy_sha256 "$final_block_val" || true)"
  fi

  if [[ "$changed" != true ]]; then
    if "$SYSTEMCTL_CMD" is-active --quiet gitrelay 2>/dev/null; then
      local startup_log_line="" policy_drift=""
      startup_log_line="$(read_latest_startup_log_line)"
      if [[ -n "$startup_log_line" ]]; then
        policy_drift="$(check_repo_policy_runtime_drift "$startup_log_line")"
        if [[ -n "$policy_drift" ]]; then
          if [[ -x "$BIN_PATH" ]]; then
            local preflight_rc=0
            run_gitrelay_check_config "$BIN_PATH" "$ENV_FILE" false || preflight_rc=$?
            if (( preflight_rc == 2 )); then
              echo "warn: ${BIN_PATH} does not support check-config; skipping preflight config validation" >&2
            elif (( preflight_rc != 0 )); then
              echo "error: preflight config validation failed; refusing to restart gitrelay for drift reconciliation" >&2
              if [[ -n "$CHECK_CONFIG_ERR" ]]; then
                printf '%s\n' "$CHECK_CONFIG_ERR" >&2
              fi
              return 1
            fi
          fi
          local restart_since
          restart_since="$(date -u '+%Y-%m-%d %H:%M:%S UTC')"
          restart_gitrelay_and_wait "$listen_addr" "error: systemctl restart gitrelay failed" || return 1
          verify_startup_log_policy_flags "$restart_since" "$exp_allowlist" "$exp_blocklist" "$exp_allow_sha" "$exp_block_sha" || return 1
          printf 'reconciled: %s (%s)\n' "$target_key" "$ENV_FILE"
          if [[ "$other_st" == "ok" ]]; then
            local analysis
            analysis="$(analyze_repo_policy_csv "$final_allow_val" "$final_block_val")"
            print_repo_policy_warnings "$analysis"
          fi
          return 0
        fi
      fi
    fi
    printf '%s\n' "$unchanged_msg"
    return 0
  fi

  local kv_spec="${target_key}=${new_val}"

  apply_env_update_with_rollback "policy" "$listen_addr" "$kv_spec" \
    verify_startup_log_policy_flags "$exp_allowlist" "$exp_blocklist" "$exp_allow_sha" "$exp_block_sha" || return 1

  case "$action" in
    add)
      printf 'added: %s to %s (%s)\n' "$norm_rule" "$target_key" "$ENV_FILE"
      ;;
    remove)
      printf 'removed: %s from %s (%s)\n' "$norm_rule" "$target_key" "$ENV_FILE"
      ;;
    clear)
      printf 'cleared: %s (%s)\n' "$target_key" "$ENV_FILE"
      ;;
  esac
  if [[ "$other_st" == "ok" ]]; then
    local analysis
    analysis="$(analyze_repo_policy_csv "$final_allow_val" "$final_block_val")"
    print_repo_policy_warnings "$analysis"
  fi
  return 0
}

if (( $# == 0 )); then
  usage
  exit 1
fi

case "$1" in
  -h|--help)
    usage
    exit 0
    ;;
  allow-list|allow-add|allow-remove|status|check-config|upgrade|rollback|feature|policy)
    subcmd="$1"
    shift
    ;;
  *)
    echo "error: unknown subcommand '$1'" >&2
    usage
    exit 1
    ;;
esac

do_restart=false
log_lines=200
base_url=""
no_rollback=false
with_ops=false
ops_path_cli=""
ops_path_cli_set=false
templates_dir=""
templates_dir_set=false
push_max_bytes=""
with_auth_passthrough=false
skip_caddy_check_cli=false
skip_caddy_check="$SKIP_CADDY_CHECK_ENV"
env_file_cli_set=false
positional=()

while (( $# > 0 )); do
  case "$1" in
    --caddyfile)
      if (( $# < 2 )); then
        echo "error: --caddyfile requires a path" >&2
        exit 1
      fi
      CADDYFILE_PATH="$2"
      shift 2
      ;;
    --site)
      if (( $# < 2 )); then
        echo "error: --site requires a domain/label" >&2
        exit 1
      fi
      SITE_NAME="$2"
      shift 2
      ;;
    --env-file)
      if (( $# < 2 )); then
        echo "error: --env-file requires a path" >&2
        exit 1
      fi
      if [[ -z "$2" ]]; then
        echo "error: --env-file requires a non-empty path" >&2
        exit 1
      fi
      ENV_FILE="$2"
      env_file_cli_set=true
      shift 2
      ;;
    --bin)
      if (( $# < 2 )); then
        echo "error: --bin requires a path" >&2
        exit 1
      fi
      BIN_PATH="$2"
      shift 2
      ;;
    --lines)
      if (( $# < 2 )); then
        echo "error: --lines requires a positive integer" >&2
        exit 1
      fi
      log_lines="$2"
      shift 2
      ;;
    --base-url)
      if (( $# < 2 )); then
        echo "error: --base-url requires a URL" >&2
        exit 1
      fi
      base_url="$2"
      shift 2
      ;;
    --no-rollback)
      no_rollback=true
      shift
      ;;
    --with-ops)
      with_ops=true
      shift
      ;;
    --ops-path)
      if (( $# < 2 )); then
        echo "error: --ops-path requires a path" >&2
        exit 1
      fi
      ops_path_cli="$2"
      ops_path_cli_set=true
      shift 2
      ;;
    --templates-dir)
      if (( $# < 2 )); then
        echo "error: --templates-dir requires a directory path" >&2
        exit 1
      fi
      templates_dir="$2"
      templates_dir_set=true
      shift 2
      ;;
    --push-max-bytes)
      if (( $# < 2 )); then
        echo "error: --push-max-bytes requires a byte count" >&2
        exit 1
      fi
      push_max_bytes="$2"
      shift 2
      ;;
    --with-auth-passthrough)
      with_auth_passthrough=true
      shift
      ;;
    --skip-caddy-check)
      skip_caddy_check_cli=true
      skip_caddy_check=true
      shift
      ;;
    --restart)
      do_restart=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      while (( $# > 0 )); do
        positional+=("$1")
        shift
      done
      break
      ;;
    -*)
      echo "error: unknown option '$1'" >&2
      usage
      exit 1
      ;;
    *)
      positional+=("$1")
      shift
      ;;
  esac
done

reject_upgrade_feature_flags() {
  local allow_skip_caddy="${1:-false}"
  if [[ -n "$base_url" ]]; then
    echo "error: --base-url is only valid with upgrade" >&2
    exit 1
  fi
  if [[ "$no_rollback" == true ]]; then
    echo "error: --no-rollback is only valid with upgrade" >&2
    exit 1
  fi
  if [[ "$with_ops" == true || "$ops_path_cli_set" == true || "$templates_dir_set" == true ]]; then
    echo "error: --with-ops, --ops-path, and --templates-dir are only valid with upgrade" >&2
    exit 1
  fi
  if [[ -n "$push_max_bytes" ]]; then
    echo "error: --push-max-bytes is only valid with feature enable push" >&2
    exit 1
  fi
  if [[ "$with_auth_passthrough" == true ]]; then
    echo "error: --with-auth-passthrough is only valid with feature enable push" >&2
    exit 1
  fi
  if [[ "$skip_caddy_check_cli" == true && "$allow_skip_caddy" != true ]]; then
    echo "error: --skip-caddy-check is only valid with status or feature" >&2
    exit 1
  fi
}

if [[ "$ENV_FILE_ENV_SET" == true && -z "$ENV_FILE" ]]; then
  echo "error: GITRELAY_ENV_FILE must not be empty" >&2
  exit 1
fi

case "$subcmd" in
  allow-list)
    reject_upgrade_feature_flags
    if (( ${#positional[@]} != 0 )); then
      echo "error: allow-list takes no positional arguments" >&2
      exit 1
    fi
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is only valid with allow-add or allow-remove" >&2
      exit 1
    fi
    cmd_allow_list
    ;;
  allow-add|allow-remove)
    reject_upgrade_feature_flags
    if (( ${#positional[@]} != 1 )); then
      echo "error: ${subcmd} requires exactly one <IP_OR_CIDR> argument" >&2
      exit 1
    fi
    action="${subcmd#allow-}"
    cmd_allow_modify "$action" "${positional[0]}" "$do_restart"
    ;;
  status)
    reject_upgrade_feature_flags true
    if (( ${#positional[@]} != 0 )); then
      echo "error: status takes no positional arguments" >&2
      exit 1
    fi
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with status" >&2
      exit 1
    fi
    if [[ ! "$log_lines" =~ ^[0-9]+$ ]] || (( 10#$log_lines <= 0 )); then
      echo "error: --lines must be a positive integer, got '${log_lines}'" >&2
      exit 1
    fi
    cmd_status "$log_lines" "$skip_caddy_check"
    ;;
  check-config)
    reject_upgrade_feature_flags
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with check-config" >&2
      exit 1
    fi
    if (( ${#positional[@]} != 0 )); then
      echo "error: check-config takes no positional arguments" >&2
      exit 1
    fi
    require_env_file=false
    if [[ "$env_file_cli_set" == true || "$ENV_FILE_ENV_SET" == true ]]; then
      require_env_file=true
    fi
    cmd_check_config "$require_env_file"
    ;;
  upgrade)
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with upgrade" >&2
      exit 1
    fi
    if [[ "$skip_caddy_check_cli" == true ]]; then
      echo "error: --skip-caddy-check is only valid with status or feature" >&2
      exit 1
    fi
    if [[ -n "$push_max_bytes" || "$with_auth_passthrough" == true ]]; then
      echo "error: feature flags are not valid with upgrade" >&2
      exit 1
    fi
    if (( ${#positional[@]} != 1 )); then
      echo "error: upgrade requires exactly one <VERSION> argument" >&2
      exit 1
    fi
    if [[ "$with_ops" != true && ( "$ops_path_cli_set" == true || "$templates_dir_set" == true ) ]]; then
      echo "error: --ops-path and --templates-dir require --with-ops" >&2
      exit 1
    fi
    if [[ "$ops_path_cli_set" == true && -z "$ops_path_cli" ]]; then
      echo "error: --ops-path requires a non-empty path" >&2
      exit 1
    fi
    if [[ "$templates_dir_set" == true && -z "$templates_dir" ]]; then
      echo "error: --templates-dir requires a non-empty directory path" >&2
      exit 1
    fi
    effective_ops_path="$OPS_PATH_ENV"
    if [[ "$ops_path_cli_set" == true ]]; then
      effective_ops_path="$ops_path_cli"
    fi
    cmd_upgrade "${positional[0]}" "$base_url" "$no_rollback" "$with_ops" "$effective_ops_path" "$templates_dir"
    ;;
  rollback)
    reject_upgrade_feature_flags
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with rollback" >&2
      exit 1
    fi
    if (( ${#positional[@]} != 0 )); then
      echo "error: rollback takes no positional arguments" >&2
      exit 1
    fi
    cmd_rollback
    ;;
  feature)
    if [[ "$do_restart" == true || -n "$base_url" || "$no_rollback" == true || "$with_ops" == true || "$ops_path_cli_set" == true || "$templates_dir_set" == true ]]; then
      echo "error: --restart and upgrade flags are not valid with feature" >&2
      exit 1
    fi
    if (( ${#positional[@]} < 1 )); then
      echo "error: feature requires a subcommand (list, enable, disable)" >&2
      usage
      exit 1
    fi
    feature_action="${positional[0]}"
    case "$feature_action" in
      list)
        if (( ${#positional[@]} != 1 )); then
          echo "error: feature list takes no extra arguments" >&2
          exit 1
        fi
        if [[ -n "$push_max_bytes" || "$with_auth_passthrough" == true ]]; then
          echo "error: --push-max-bytes and --with-auth-passthrough are not valid with feature list" >&2
          exit 1
        fi
        cmd_feature_list
        ;;
      enable|disable)
        if (( ${#positional[@]} != 2 )); then
          echo "error: feature ${feature_action} requires exactly one <NAME> argument" >&2
          exit 1
        fi
        cmd_feature_modify "$feature_action" "${positional[1]}" "$push_max_bytes" "$with_auth_passthrough" "$skip_caddy_check"
        ;;
      *)
        echo "error: unknown feature action '${feature_action}' (expected: list, enable, disable)" >&2
        usage
        exit 1
        ;;
    esac
    ;;
  policy)
    reject_upgrade_feature_flags
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with policy" >&2
      exit 1
    fi
    if (( ${#positional[@]} < 1 )); then
      echo "error: policy requires a subcommand (list, allow-add, allow-remove, allow-clear, block-add, block-remove, block-clear)" >&2
      usage
      exit 1
    fi
    policy_action="${positional[0]}"
    case "$policy_action" in
      list)
        if (( ${#positional[@]} != 1 )); then
          echo "error: policy list takes no extra arguments" >&2
          exit 1
        fi
        cmd_policy_list
        ;;
      allow-add|allow-remove|block-add|block-remove)
        if (( ${#positional[@]} != 2 )); then
          echo "error: policy ${policy_action} requires exactly one <RULE> argument" >&2
          exit 1
        fi
        cmd_policy_modify "${policy_action%%-*}" "${policy_action#*-}" "${positional[1]}"
        ;;
      allow-clear|block-clear)
        if (( ${#positional[@]} != 1 )); then
          echo "error: policy ${policy_action} takes no extra arguments" >&2
          exit 1
        fi
        cmd_policy_modify "${policy_action%%-*}" "clear" ""
        ;;
      *)
        echo "error: unknown policy action '${policy_action}' (expected: list, allow-add, allow-remove, allow-clear, block-add, block-remove, block-clear)" >&2
        usage
        exit 1
        ;;
    esac
    ;;
esac
