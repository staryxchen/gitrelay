#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage:
  coverage-summary.sh --head-sha SHA [--module MOD] HEAD_COVER
  coverage-summary.sh --base-sha SHA --head-sha SHA [--module MOD] [--base-module MOD] BASE_COVER HEAD_COVER
EOF
  exit 2
}

base_sha=""
head_sha=""
module=""
base_module=""

while [ "$#" -gt 0 ]; do
  case "$1" in
    --base-sha)
      [ "$#" -ge 2 ] || usage
      base_sha="$2"
      shift 2
      ;;
    --head-sha)
      [ "$#" -ge 2 ] || usage
      head_sha="$2"
      shift 2
      ;;
    --module)
      [ "$#" -ge 2 ] || usage
      module="$2"
      shift 2
      ;;
    --base-module)
      [ "$#" -ge 2 ] || usage
      base_module="$2"
      shift 2
      ;;
    -h|--help)
      usage
      ;;
    --)
      shift
      break
      ;;
    -*)
      usage
      ;;
    *)
      break
      ;;
  esac
done

[ -n "$head_sha" ] || usage
head_short="${head_sha:0:7}"

if [ -n "$base_sha" ]; then
  [ "$#" -eq 2 ] || usage
  base_cover="$1"
  head_cover="$2"
  base_short="${base_sha:0:7}"
  [ -r "$base_cover" ] || { echo "error: unreadable base cover profile: $base_cover" >&2; exit 1; }
else
  [ "$#" -eq 1 ] || usage
  base_cover=""
  head_cover="$1"
fi

[ -r "$head_cover" ] || { echo "error: unreadable head cover profile: $head_cover" >&2; exit 1; }

# Parse one coverprofile into tab-separated lines:
#   TOTAL	<cov>	<tot>
#   FILE	<relpath>	<cov>	<tot>
parse_profile() {
  local profile="$1"
  local mod="$2"
  awk -v mod="$mod" '
    BEGIN {
      prefix = (mod != "" ? mod "/" : "")
      plen = length(prefix)
    }
    /^mode:/ || NF < 3 { next }
    {
      block = $1
      colon = index(block, ":")
      if (colon == 0) next
      file = substr(block, 1, colon - 1)
      if (plen > 0 && substr(file, 1, plen) == prefix) {
        file = substr(file, plen + 1)
      }
      st = $2 + 0
      cnt = $3 + 0
      if (!(block in seen)) {
        seen[block] = 1
        tot[file] += st
        all_tot += st
      }
      if (cnt > 0 && !(block in hit)) {
        hit[block] = 1
        cov[file] += st
        all_cov += st
      }
    }
    END {
      if (all_tot <= 0) exit 1
      printf "TOTAL\t%d\t%d\n", all_cov + 0, all_tot + 0
      for (f in tot) {
        printf "FILE\t%s\t%d\t%d\n", f, cov[f] + 0, tot[f] + 0
      }
    }
  ' "$profile"
}

extract_total() {
  printf '%s\n' "$1" | awk -F'\t' '$1 == "TOTAL" { print $2, $3; exit }'
}

render_details_header() {
  local cov="$1"
  local tot="$2"
  if [ "$cov" -eq "$tot" ]; then
    echo "<details>"
    echo "<summary>Per-file coverage (all 100.0%)</summary>"
  else
    echo "<details open>"
    echo "<summary>Per-file coverage (${cov}/${tot} statements)</summary>"
  fi
}

awk_pct_helpers='
function round_pct(cov, tot) {
  return sprintf("%.1f", (100.0 * cov) / tot) + 0
}
function fmt_delta(hp, bp,    d) {
  d = hp - bp
  if (d > -0.05 && d < 0.05) d = 0
  return sprintf("%+.1f%%", d)
}
'

if [ -z "$base_cover" ]; then
  head_data="$(parse_profile "$head_cover" "$module")"
  read -r head_cov head_tot <<< "$(extract_total "$head_data")"
  head_pct="$(awk -v c="$head_cov" -v t="$head_tot" 'BEGIN { printf "%.1f%%", (100.0 * c) / t }')"

  cat <<EOF
## Coverage (\`${head_short}\`)

Total statements: **${head_pct}** (${head_cov}/${head_tot})

EOF
  render_details_header "$head_cov" "$head_tot"
  cat <<'EOF'

| File | Coverage | Statements |
| --- | --- | --- |
EOF
  printf '%s\n' "$head_data" | awk -F'\t' '$1 == "FILE" {
    printf "%s\t| `%s` | %.1f%% | %d/%d |\n", $2, $2, ($4 > 0 ? (100.0 * $3) / $4 : 0.0), $3, $4
  }' | LC_ALL=C sort | cut -f2-
  cat <<'EOF'

</details>
EOF
  exit 0
fi

base_data="$(parse_profile "$base_cover" "${base_module:-$module}")"
head_data="$(parse_profile "$head_cover" "$module")"

read -r base_cov base_tot <<< "$(extract_total "$base_data")"
read -r head_cov head_tot <<< "$(extract_total "$head_data")"

read -r base_pct head_pct delta_pct <<< "$(awk -v bc="$base_cov" -v bt="$base_tot" -v hc="$head_cov" -v ht="$head_tot" "${awk_pct_helpers}"'
BEGIN {
  bp = round_pct(bc, bt)
  hp = round_pct(hc, ht)
  printf "%.1f%% %.1f%% %s\n", bp, hp, fmt_delta(hp, bp)
}')"

cat <<EOF
## Coverage

| Commit | Statements |
| --- | --- |
| main \`${base_short}\` | ${base_pct} (${base_cov}/${base_tot}) |
| head \`${head_short}\` | ${head_pct} (${head_cov}/${head_tot}) |
| Difference | ${delta_pct} |

EOF

render_details_header "$head_cov" "$head_tot"

cat <<'EOF'

| File | main | head | Diff | Statements |
| --- | --- | --- | --- | --- |
EOF

awk -F'\t' "${awk_pct_helpers}"'
  $1 == "BASE" {
    f = $2; has_b[f] = 1; bc[f] = $3 + 0; bt[f] = $4 + 0; files[f] = 1; next
  }
  $1 == "HEAD" {
    f = $2; has_h[f] = 1; hc[f] = $3 + 0; ht[f] = $4 + 0; files[f] = 1; next
  }
  END {
    for (f in files) {
      b_str = "-"
      h_str = "-"
      d_str = "-"
      s_str = "-"
      if (has_b[f] && bt[f] > 0) {
        bp = round_pct(bc[f], bt[f])
        b_str = sprintf("%.1f%%", bp)
      }
      if (has_h[f] && ht[f] > 0) {
        hp = round_pct(hc[f], ht[f])
        h_str = sprintf("%.1f%%", hp)
        s_str = sprintf("%d/%d", hc[f], ht[f])
      }
      if (has_b[f] && bt[f] > 0 && has_h[f] && ht[f] > 0) {
        d_str = fmt_delta(hp, bp)
      }
      printf "%s\t| `%s` | %s | %s | %s | %s |\n", f, f, b_str, h_str, d_str, s_str
    }
  }
' <(printf '%s\n' "$base_data" | awk -F'\t' '$1 == "FILE" { printf "BASE\t%s\t%s\t%s\n", $2, $3, $4 }') \
  <(printf '%s\n' "$head_data" | awk -F'\t' '$1 == "FILE" { printf "HEAD\t%s\t%s\t%s\n", $2, $3, $4 }') \
  | LC_ALL=C sort | cut -f2-

cat <<'EOF'

</details>

The command is `go test -count=1 -coverprofile=cover.out ./...`. `main` is the base branch tip when this run starts. A new push reruns the workflow and updates this comment.
EOF
