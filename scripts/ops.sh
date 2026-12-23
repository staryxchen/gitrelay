#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage:
  ops.sh allow-list [--caddyfile PATH] [--site DOMAIN]
  ops.sh allow-add [--caddyfile PATH] [--site DOMAIN] [--restart] <IP_OR_CIDR>
  ops.sh allow-remove [--caddyfile PATH] [--site DOMAIN] [--restart] <IP_OR_CIDR>
  ops.sh status [--caddyfile PATH] [--site DOMAIN] [--env-file PATH] [--bin PATH] [--lines N]

Manage Caddy allowlist IPs and inspect gitrelay/Caddy runtime health.

Environment overrides:
  CADDYFILE          Path to Caddyfile (default: /etc/caddy/Caddyfile)
  RELAY_SITE         Target site block name if Caddyfile has multiple allowlists
  GITRELAY_ENV_FILE  Path to gitrelay env file (default: /etc/gitrelay/gitrelay.env)
  GITRELAY_BIN       Path to gitrelay binary (default: /usr/local/bin/gitrelay)
  CADDY_BIN          Caddy binary (default: caddy or /usr/local/bin/caddy)
  SYSTEMCTL_BIN      systemctl binary (default: systemctl)
  JOURNALCTL_BIN     journalctl binary (default: journalctl)
  SS_BIN             ss binary (default: ss)
  CURL_BIN           curl binary (default: curl)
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

CADDYFILE_PATH="${CADDYFILE:-/etc/caddy/Caddyfile}"
SITE_NAME="${RELAY_SITE:-}"
ENV_FILE="${GITRELAY_ENV_FILE:-/etc/gitrelay/gitrelay.env}"
BIN_PATH="${GITRELAY_BIN:-/usr/local/bin/gitrelay}"
CADDY_CMD="$(resolve_caddy_bin)"
SYSTEMCTL_CMD="${SYSTEMCTL_BIN:-systemctl}"
JOURNALCTL_CMD="${JOURNALCTL_BIN:-journalctl}"
SS_CMD="${SS_BIN:-ss}"
CURL_CMD="${CURL_BIN:-curl}"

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

join_lines_semicolon() {
  awk 'NR == 1 { s = $0; next } { s = s "; " $0 } END { print s }' <<< "$1"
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
    function normalize_label(tok,    q) {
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
      has_443 = 0
      for (i = 1; i <= NF; i++) {
        if ($i ~ /(^|:)443$/ && $i !~ /^\*:80$/) {
          # ss -tlnp columns: State Recv-Q Send-Q Local_Address:Port Peer_Address:Port Process
          if (i == 4) {
            has_443 = 1
            break
          }
        }
      }
      if (!has_443) next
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

  local lock_file="${CADDYFILE_PATH}.ops.lock"
  local lock_acquired=false
  local tmp_rendered=""
  local err_file=""
  cleanup_mod() {
    rm -f "$tmp_rendered" "$err_file"
    if [[ "$lock_acquired" == true ]]; then
      exec 9>&- 2>/dev/null || true
    fi
    trap - RETURN
  }
  trap cleanup_mod RETURN

  if command -v flock >/dev/null 2>&1; then
    exec 9>"$lock_file"
    if ! flock -w 30 9; then
      exec 9>&- 2>/dev/null || true
      echo "error: timed out waiting for lock ${lock_file}" >&2
      return 1
    fi
    lock_acquired=true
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

  if [[ "$do_restart" == true ]]; then
    "$SYSTEMCTL_CMD" restart caddy
  else
    "$SYSTEMCTL_CMD" reload caddy
  fi

  if ! "$SYSTEMCTL_CMD" is-active --quiet caddy; then
    echo "error: caddy is not active after reload/restart" >&2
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
  awk '
    BEGIN { val = "" }
    {
      line = $0
      sub(/\r$/, "", line)
      sub(/^[ \t]+/, "", line)
      if (line == "" || substr(line, 1, 1) == "#" || substr(line, 1, 1) == ";") next
      sub(/^export[ \t]+/, "", line)
      if (substr(line, 1, 12) == "LISTEN_ADDR=") {
        v = substr(line, 13)
        sub(/[ \t]+$/, "", v)
        if (length(v) >= 2 && ((substr(v, 1, 1) == "\"" && substr(v, length(v), 1) == "\"") || (substr(v, 1, 1) == "'"'"'" && substr(v, length(v), 1) == "'"'"'"))) {
          v = substr(v, 2, length(v) - 2)
        }
        val = v
      }
    }
    END {
      if (val == "") val = "127.0.0.1:8080"
      printf "%s", val
    }
  ' "$ENV_FILE"
}

resolve_feature_flags() {
  if [[ ! -f "$ENV_FILE" ]]; then
    printf 'ok\tauth_passthrough=false push=false release_download=false archive_download=false\t\n'
    return 0
  fi
  awk '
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
    BEGIN {
      keys[1] = "ENABLE_AUTH_PASSTHROUGH"; labels[1] = "auth_passthrough"
      keys[2] = "ENABLE_PUSH";             labels[2] = "push"
      keys[3] = "ENABLE_RELEASE_DOWNLOAD"; labels[3] = "release_download"
      keys[4] = "ENABLE_ARCHIVE_DOWNLOAD"; labels[4] = "archive_download"
      for (i = 1; i <= 4; i++) {
        seen[keys[i]] = 0
        raw[keys[i]] = ""
      }
    }
    {
      line = $0
      sub(/\r$/, "", line)
      sub(/^[ \t]+/, "", line)
      if (line == "" || substr(line, 1, 1) == "#" || substr(line, 1, 1) == ";") next
      sub(/^export[ \t]+/, "", line)
      for (i = 1; i <= 4; i++) {
        k = keys[i]
        prefix = k "="
        if (substr(line, 1, length(prefix)) == prefix) {
          seen[k] = 1
          raw[k] = strip_quotes(substr(line, length(prefix) + 1))
          break
        }
      }
    }
    END {
      status = "ok"
      summary = ""
      reasons = ""
      for (i = 1; i <= 4; i++) {
        k = keys[i]
        if (!seen[k]) {
          state[k] = "false"
        } else {
          state[k] = parse_go_bool(raw[k])
          if (state[k] == "invalid") {
            status = "warn"
            reasons = (reasons == "" ? "invalid boolean for " k : reasons "; invalid boolean for " k)
          }
        }
        summary = (summary == "" ? labels[i] "=" state[k] : summary " " labels[i] "=" state[k])
      }
      if (state["ENABLE_PUSH"] == "true" && state["ENABLE_AUTH_PASSTHROUGH"] == "false") {
        status = "warn"
        reasons = (reasons == "" ? "ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true" : reasons "; ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true")
      }
      printf "%s\t%s\t%s\n", status, summary, reasons
    }
  ' "$ENV_FILE"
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

cmd_status() {
  local log_lines="$1"
  local fail_count=0
  local warn_count=0

  if ! check_systemd_unit gitrelay; then
    fail_count=$((fail_count + 1))
  fi

  if ! check_systemd_unit caddy; then
    fail_count=$((fail_count + 1))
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
    if bin_version="$("$BIN_PATH" --version 2>/dev/null)" && [[ -n "$bin_version" ]]; then
      IFS= read -r bin_version <<< "$bin_version"
      bin_version="${bin_version%$'\r'}"
      printf '[OK] version: %s\n' "$bin_version"
    else
      printf '[WARN] version: unavailable (%s --version failed)\n' "$BIN_PATH"
      warn_count=$((warn_count + 1))
    fi
  fi

  if [[ "$env_readable" == true ]]; then
    local feat_line feat_status feat_summary feat_reason
    feat_line="$(resolve_feature_flags)"
    IFS=$'\t' read -r feat_status feat_summary feat_reason <<< "$feat_line"
    if [[ "$feat_status" == "ok" ]]; then
      printf '[OK] features: %s\n' "$feat_summary"
    else
      printf '[WARN] features: %s (%s)\n' "$feat_summary" "$feat_reason"
      warn_count=$((warn_count + 1))
    fi
  fi

  if [[ "$listen_valid" == true ]] && ! validate_loopback_listen_addr "$listen_addr"; then
    printf '[FAIL] LISTEN_ADDR is not a valid loopback host:port: %s\n' "$listen_addr"
    fail_count=$((fail_count + 1))
    listen_valid=false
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
    elif LISTEN_ADDR="$listen_addr" "$BIN_PATH" healthcheck >/dev/null 2>&1; then
      printf '[OK] gitrelay healthcheck (%s): passed\n' "$listen_addr"
    else
      printf '[FAIL] gitrelay healthcheck (%s): failed\n' "$listen_addr"
      fail_count=$((fail_count + 1))
    fi

    local metrics_url="http://${listen_addr}/metrics"
    local metrics_body metrics_summary
    if metrics_body="$("$CURL_CMD" -fsS --max-time 5 "$metrics_url" 2>/dev/null)" \
      && metrics_summary="$(awk '
        /^gitrelay_requests_total[ \t]+/          && NF == 2 && $2 ~ /^[0-9]+$/ { req = $2; has_req = 1 }
        /^gitrelay_active_requests[ \t]+/         && NF == 2 && $2 ~ /^[0-9]+$/ { act = $2; has_act = 1 }
        /^gitrelay_upstream_errors_total[ \t]+/   && NF == 2 && $2 ~ /^[0-9]+$/ { uerr = $2; has_uerr = 1 }
        /^gitrelay_uptime_seconds[ \t]+/          && NF == 2 && $2 ~ /^[0-9]+$/ { up = $2; has_up = 1 }
        /^gitrelay_receive_pack_total[ \t]+/      && NF == 2 && $2 ~ /^[0-9]+$/ { rpack = $2; has_rpack = 1 }
        /^gitrelay_release_downloads_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { reldl = $2; has_reldl = 1 }
        /^gitrelay_archive_downloads_total[ \t]+/ && NF == 2 && $2 ~ /^[0-9]+$/ { arcdl = $2; has_arcdl = 1 }
        END {
          if (!has_req || !has_act || !has_uerr || !has_up) exit 1
          out = sprintf("requests=%s active=%s upstream_errors=%s uptime_s=%s", req, act, uerr, up)
          if (has_rpack) out = out sprintf(" receive_pack=%s", rpack)
          if (has_reldl) out = out sprintf(" release_downloads=%s", reldl)
          if (has_arcdl) out = out sprintf(" archive_downloads=%s", arcdl)
          printf "%s", out
        }
      ' <<< "$metrics_body")"; then
      printf '[OK] metrics (%s): %s\n' "$metrics_url" "$metrics_summary"
    else
      printf '[FAIL] metrics (%s): unreachable or incomplete payload\n' "$metrics_url"
      fail_count=$((fail_count + 1))
    fi
  fi

  local ss_rc=0
  set +e
  check_caddy_443_listeners "status"
  ss_rc=$?
  set -e
  if (( ss_rc == 2 )); then
    warn_count=$((warn_count + 1))
  fi

  if [[ ! -r "$CADDYFILE_PATH" ]]; then
    printf '[FAIL] Caddyfile allowlist (%s): file not readable\n' "$CADDYFILE_PATH"
    fail_count=$((fail_count + 1))
  else
    local allow_summary allow_err
    allow_err="$(mktemp)"
    if allow_summary="$(run_caddyfile_awk list "$CADDYFILE_PATH" "$SITE_NAME" "" 2>"$allow_err")"; then
      printf '[OK] allowlist: %s\n' "$(join_lines_semicolon "$allow_summary")"
    else
      printf '[FAIL] Caddyfile allowlist (%s): %s\n' "$CADDYFILE_PATH" "$(tr '\n' ' ' < "$allow_err" | sed 's/ $//')"
      fail_count=$((fail_count + 1))
    fi
    rm -f "$allow_err"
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

  printf 'Summary: failures=%d, warnings=%d\n' "$fail_count" "$warn_count"
  if (( fail_count > 0 )); then
    return 1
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
  allow-list|allow-add|allow-remove|status)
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
      ENV_FILE="$2"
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
    --restart)
      do_restart=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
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

case "$subcmd" in
  allow-list)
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
    if (( ${#positional[@]} != 1 )); then
      echo "error: ${subcmd} requires exactly one <IP_OR_CIDR> argument" >&2
      exit 1
    fi
    action="${subcmd#allow-}"
    cmd_allow_modify "$action" "${positional[0]}" "$do_restart"
    ;;
  status)
    if (( ${#positional[@]} != 0 )); then
      echo "error: status takes no positional arguments" >&2
      exit 1
    fi
    if [[ "$do_restart" == true ]]; then
      echo "error: --restart is not valid with status" >&2
      exit 1
    fi
    if [[ ! "$log_lines" =~ ^[0-9]+$ ]] || (( log_lines <= 0 )); then
      echo "error: --lines must be a positive integer, got '${log_lines}'" >&2
      exit 1
    fi
    cmd_status "$log_lines"
    ;;
esac
