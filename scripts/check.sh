#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<EOF
usage: $0 [--fast]

Run local verification checks for gitrelay.

Options:
  --fast      Run fast static checks only (gofmt, go vet, bash -n)
  -h, --help  Show this help message
EOF
}

fast=false
case "${1:-}" in
  "")
    ;;
  --fast)
    fast=true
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
  shopt -s nullglob
  for script in scripts/*.sh .githooks/*; do
    if [[ -f "$script" ]]; then
      bash -n "$script"
    fi
  done
  shopt -u nullglob
}

check_gofmt
go vet ./...
check_shell_syntax

if [[ "$fast" == true ]]; then
  exit 0
fi

go test -race -count=1 ./...
./scripts/test-ops.sh
./scripts/test-verify-e2e.sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/gitrelay ./gitrelay
