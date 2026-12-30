#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<EOF
usage: $0 [--fast | --gofmt | --shell-syntax]

Run local verification checks for gitrelay.

Options:
  --fast          Run fast static checks only (gofmt, go vet, bash -n)
  --gofmt         Run Go formatting check only (gofmt)
  --shell-syntax  Run shell syntax check only (bash -n)
  -h, --help      Show this help message
EOF
}

mode="all"
case "${1:-}" in
  "")
    ;;
  --fast)
    mode="fast"
    shift
    ;;
  --gofmt)
    mode="gofmt"
    shift
    ;;
  --shell-syntax)
    mode="shell-syntax"
    shift
    ;;
  -h|--help)
    usage
    exit 0
    ;;
  *)
    usage >&2
    exit 1
    ;;
esac

if (( $# > 0 )); then
  usage >&2
  exit 1
fi

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$repo_root"

check_gofmt() {
  local unformatted
  unformatted="$(gofmt -l .)"
  if [[ -n "$unformatted" ]]; then
    echo "error: gofmt found unformatted Go files:" >&2
    gofmt -d . >&2 || true
    exit 1
  fi
}

check_shell_syntax() {
  local script
  local -a files=()
  shopt -s nullglob
  for script in scripts/*.sh .githooks/*; do
    if [[ -f "$script" ]]; then
      files+=("$script")
      bash -n "$script"
    fi
  done
  shopt -u nullglob
  if (( ${#files[@]} == 0 )); then
    echo "error: no shell scripts or git hooks found" >&2
    exit 1
  fi
}

case "$mode" in
  gofmt)
    check_gofmt
    exit 0
    ;;
  shell-syntax)
    check_shell_syntax
    exit 0
    ;;
esac

check_gofmt
go vet ./...
check_shell_syntax

if [[ "$mode" == "fast" ]]; then
  exit 0
fi

go test -race -count=1 ./...
./scripts/test-ops.sh
./scripts/test-verify-e2e.sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/gitrelay ./gitrelay
