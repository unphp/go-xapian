#!/usr/bin/env bash
# Build/run helper for the pure-Go go-xapian.  No cgo, no C++ toolchain,
# no libxapian.  Usage: ./build.sh [test|demo|vet|fmt|all|server]
set -euo pipefail
cd "$(dirname "$0")"

GOBIN="${GOBIN:=$HOME/toolchains/go/bin}"
if [ -d "$HOME/toolchains/go" ]; then
  # Isolate from the container's stale preinstalled GOROOT (/data/opt/go).
  export GOROOT="$HOME/toolchains/go"
fi
export PATH="$GOBIN:$PATH"
export CGO_ENABLED=0
export GOTOOLCHAIN=local
export GOPROXY=off

cmd="${1:-test}"
case "$cmd" in
  test)      if [ -n "${VERBOSE:-}" ]; then go test -v ./...; else go test ./...; fi ;;
  demo)      go run ./examples/basic ;;
  vet)       go vet ./... ;;
  fmt)       gofmt -l -w . ;;
  all|build) go build ./... ;;
  server)    mkdir -p bin && go build -o bin/xapian-remoteserver ./cmd/xapian-remoteserver && echo "built $(pwd)/bin/xapian-remoteserver" ;;
  *)         echo "usage: $0 [test|demo|vet|fmt|all|server]" >&2; exit 2 ;;
esac
