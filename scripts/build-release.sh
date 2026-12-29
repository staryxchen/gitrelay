#!/usr/bin/env bash
set -euo pipefail

TARGETS=("linux/amd64" "linux/arm64")

smoke=false
if [[ "${1:-}" == "--smoke" ]]; then
  smoke=true
  shift
fi

if (( $# > 1 )); then
  echo "usage: $0 [--smoke] [OUT_DIR]" >&2
  exit 1
fi

if (( $# == 1 )); then
  out_dir="$1"
else
  out_dir="dist"
fi

if [[ -z "$out_dir" || "$out_dir" == -* ]]; then
  echo "usage: $0 [--smoke] [OUT_DIR]" >&2
  exit 1
fi

caller_pwd="$(pwd -P)"
case "$out_dir" in
  /*) out_dir_target="$out_dir" ;;
  *) out_dir_target="${caller_pwd}/${out_dir}" ;;
esac

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$repo_root"

version="${GITRELAY_VERSION:-dev}"
if [[ -n "${GITRELAY_COMMIT:-}" ]]; then
  commit="$GITRELAY_COMMIT"
elif head_sha="$(git rev-parse HEAD 2>/dev/null)"; then
  commit="$head_sha"
  if [[ -n "$(git status --porcelain 2>/dev/null)" ]]; then
    commit="${commit}-dirty"
  fi
else
  commit="unknown"
fi
build_time="${GITRELAY_BUILD_TIME:-$(TZ=UTC date '+%Y-%m-%dT%H:%M:%SZ')}"

if [[ ! "$version" =~ ^[0-9A-Za-z._+-]+$ ]]; then
  echo "error: GITRELAY_VERSION must match ^[0-9A-Za-z._+-]+$, got '${version}'" >&2
  exit 1
fi
if [[ ! "$commit" =~ ^([0-9a-fA-F]{7,40}(-dirty)?|unknown)$ ]]; then
  echo "error: GITRELAY_COMMIT must match ^([0-9a-fA-F]{7,40}(-dirty)?|unknown)$, got '${commit}'" >&2
  exit 1
fi
if [[ ! "$build_time" =~ ^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z|unknown)$ ]]; then
  echo "error: GITRELAY_BUILD_TIME must match UTC RFC3339 or 'unknown', got '${build_time}'" >&2
  exit 1
fi

LDFLAGS="-s -w -X main.version=${version} -X main.commit=${commit} -X main.buildTime=${build_time}"

stage_dir="$(mktemp -d)"
server_pid=""

cleanup() {
  if [[ -n "$server_pid" ]] && kill -0 "$server_pid" 2>/dev/null; then
    kill -TERM "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$stage_dir"
}
trap cleanup EXIT

sha256_compute() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    echo "error: neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

sha256_check() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -c "$@"
  else
    echo "error: neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

pick_free_port() {
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import socket; s = socket.socket(socket.AF_INET, socket.SOCK_STREAM); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'
    return
  fi
  local p
  for p in $(seq 28080 28180); do
    if ! (echo >/dev/tcp/127.0.0.1/"$p") >/dev/null 2>&1; then
      echo "$p"
      return
    fi
  done
  echo "error: unable to find a free loopback port" >&2
  return 1
}

built_names=()
for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  bin_name="gitrelay-${os}-${arch}"
  bin_path="${stage_dir}/${bin_name}"

  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags="$LDFLAGS" -o "$bin_path" ./gitrelay

  if command -v readelf >/dev/null 2>&1; then
    case "$arch" in
      amd64) expected_machine="X86-64" ;;
      arm64) expected_machine="AArch64" ;;
      *)
        echo "error: unsupported architecture '${arch}'" >&2
        exit 1
        ;;
    esac

    elf_header="$(LC_ALL=C readelf -h "$bin_path")"
    if ! grep -Eq "Machine:.*${expected_machine}" <<<"$elf_header"; then
      echo "error: ${bin_name} ELF Machine does not match ${expected_machine}" >&2
      exit 1
    fi

    if LC_ALL=C readelf -l "$bin_path" | grep -Eq '^[[:space:]]*INTERP([[:space:]]|$)'; then
      echo "error: ${bin_name} contains an ELF INTERP header and is not statically linked" >&2
      exit 1
    fi
  fi

  built_names+=("$bin_name")
done

ops_bundle_name="gitrelay-ops.tar.gz"
ops_stage="${stage_dir}/ops-bundle"
mkdir -p "${ops_stage}/scripts" "${ops_stage}/deploy"

if [[ ! -f scripts/ops.sh ]]; then
  echo "error: missing scripts/ops.sh" >&2
  exit 1
fi
install -m 0755 scripts/ops.sh "${ops_stage}/scripts/ops.sh"

shopt -s nullglob
raw_deploy_files=(deploy/*)
shopt -u nullglob

deploy_entries=()
for deploy_file in "${raw_deploy_files[@]}"; do
  if [[ -f "$deploy_file" && ! -L "$deploy_file" ]]; then
    base_name="$(basename "$deploy_file")"
    install -m 0644 "$deploy_file" "${ops_stage}/deploy/${base_name}"
    deploy_entries+=("deploy/${base_name}")
  fi
done

if (( ${#deploy_entries[@]} == 0 )); then
  echo "error: deploy/ contains no template files to bundle" >&2
  exit 1
fi

mapfile -t bundle_entries < <(printf '%s\n' "${deploy_entries[@]}" "scripts/ops.sh" | LC_ALL=C sort)

if tar --version 2>/dev/null | grep -qi 'gnu tar'; then
  tar --format=ustar --owner=0 --group=0 --numeric-owner --mtime='@0' \
    -cf - -C "$ops_stage" "${bundle_entries[@]}" | gzip -n > "${stage_dir}/${ops_bundle_name}"
else
  tar --format=ustar -cf - -C "$ops_stage" "${bundle_entries[@]}" | gzip -n > "${stage_dir}/${ops_bundle_name}"
fi
chmod 0644 "${stage_dir}/${ops_bundle_name}"

built_names+=("$ops_bundle_name")
mapfile -t sorted_names < <(printf '%s\n' "${built_names[@]}" | LC_ALL=C sort)

(
  cd "$stage_dir"
  sha256_compute "${sorted_names[@]}" > SHA256SUMS
  sha256_check SHA256SUMS >/dev/null
)

if [[ "$smoke" == true ]]; then
  mapfile -t archive_entries < <(tar -tzf "${stage_dir}/${ops_bundle_name}")
  expected_listing="$(printf '%s\n' "${bundle_entries[@]}")"
  actual_listing="$(printf '%s\n' "${archive_entries[@]}")"
  if [[ "$actual_listing" != "$expected_listing" ]]; then
    echo "error: smoke ${ops_bundle_name} contents did not match expected entries" >&2
    exit 1
  fi

  smoke_ops_dir="${stage_dir}/smoke-ops"
  mkdir -p "$smoke_ops_dir"
  tar -xzf "${stage_dir}/${ops_bundle_name}" -C "$smoke_ops_dir"

  if [[ ! -x "${smoke_ops_dir}/scripts/ops.sh" || -L "${smoke_ops_dir}/scripts/ops.sh" ]]; then
    echo "error: smoke ${ops_bundle_name} scripts/ops.sh is missing or not executable" >&2
    exit 1
  fi
  bash -n "${smoke_ops_dir}/scripts/ops.sh"
  if ! cmp -s scripts/ops.sh "${smoke_ops_dir}/scripts/ops.sh"; then
    echo "error: smoke ${ops_bundle_name} scripts/ops.sh does not match source" >&2
    exit 1
  fi

  for required_tpl in deploy/gitrelay.service deploy/gitrelay.env.example deploy/gitrelay.caddy deploy/gitrelay.nginx.conf; do
    if [[ ! -f "${smoke_ops_dir}/${required_tpl}" || -L "${smoke_ops_dir}/${required_tpl}" ]]; then
      echo "error: smoke ${ops_bundle_name} missing required template ${required_tpl}" >&2
      exit 1
    fi
    if ! cmp -s "$required_tpl" "${smoke_ops_dir}/${required_tpl}"; then
      echo "error: smoke ${ops_bundle_name} ${required_tpl} does not match source" >&2
      exit 1
    fi
  done
fi

if [[ "$smoke" == true && "$(uname -s)" == "Linux" && "$(uname -m)" == "x86_64" ]]; then
  port="$(pick_free_port)"
  listen_addr="127.0.0.1:${port}"
  smoke_bin="${stage_dir}/gitrelay-linux-amd64"
  expected_version="gitrelay ${version} (commit ${commit}, built ${build_time})"

  got_flag="$("$smoke_bin" --version)"
  if [[ "$got_flag" != "$expected_version" ]]; then
    echo "error: smoke --version output '${got_flag}' did not match '${expected_version}'" >&2
    exit 1
  fi

  got_sub="$("$smoke_bin" version)"
  if [[ "$got_sub" != "$expected_version" ]]; then
    echo "error: smoke version output '${got_sub}' did not match '${expected_version}'" >&2
    exit 1
  fi

  bad_rc=0
  if command -v timeout >/dev/null 2>&1; then
    LISTEN_ADDR="$listen_addr" timeout 5 "$smoke_bin" --unknown-flag >/dev/null 2>&1 || bad_rc=$?
  else
    LISTEN_ADDR="$listen_addr" "$smoke_bin" --unknown-flag >/dev/null 2>&1 || bad_rc=$?
  fi
  if (( bad_rc != 2 )); then
    echo "error: smoke expected exit code 2 for --unknown-flag, got ${bad_rc}" >&2
    exit 1
  fi

  LISTEN_ADDR="$listen_addr" "$smoke_bin" >/dev/null 2>&1 &
  server_pid="$!"

  healthy=false
  for _ in $(seq 1 30); do
    if LISTEN_ADDR="$listen_addr" "$smoke_bin" healthcheck >/dev/null 2>&1; then
      healthy=true
      break
    fi
    if ! kill -0 "$server_pid" 2>/dev/null; then
      break
    fi
    sleep 0.1
  done

  if [[ "$healthy" != true ]]; then
    echo "error: smoke test healthcheck did not succeed on ${listen_addr}" >&2
    exit 1
  fi

  kill -TERM "$server_pid"
  wait "$server_pid"
  server_pid=""
fi

mkdir -p "$out_dir_target"
out_dir_abs="$(cd "$out_dir_target" && pwd -P)"

for name in "${sorted_names[@]}"; do
  tmp_dest="${out_dir_abs}/.${name}.tmp.$$"
  if [[ "$name" == *.tar.gz ]]; then
    install -m 0644 "${stage_dir}/${name}" "$tmp_dest"
  else
    install -m 0755 "${stage_dir}/${name}" "$tmp_dest"
  fi
  mv -f "$tmp_dest" "${out_dir_abs}/${name}"
done

tmp_sums="${out_dir_abs}/.SHA256SUMS.tmp.$$"
install -m 0644 "${stage_dir}/SHA256SUMS" "$tmp_sums"
mv -f "$tmp_sums" "${out_dir_abs}/SHA256SUMS"

(
  cd "$out_dir_abs"
  sha256_check SHA256SUMS
)
