#!/usr/bin/env bash
# Build/run helper for go-xapian.  Sets up the user-local toolchain env and
# forwards to the go command.  Usage: ./build.sh [test|demo|vet|fmt|all]
#
# Override toolchain locations via environment, e.g.:
#   SYSROOT=/usr XPREFIX=/usr GXX=/usr/bin/g++ ./build.sh test
set -euo pipefail
cd "$(dirname "$0")"

: "${SYSROOT:=$HOME/toolchains/root}"
: "${XPREFIX:=$HOME/toolchains/xprefix/usr}"
: "${GOBIN:=$HOME/toolchains/go/bin}"
: "${GXX:=$SYSROOT/usr/bin/g++-14}"

# Isolate from any system-wide GOROOT/GOCACHE settings (this container ships a
# preinstalled go1.24 tree at /data/opt/go via the GOROOT env var; mixing it
# with our 1.27 toolchain breaks the build).
export GOROOT="$HOME/toolchains/go"
# SYSROOT/usr/bin carries the relocated binutils (as/ld) the gcc drivers spawn.
export PATH="$GOBIN:$SYSROOT/usr/bin:$PATH"
# Relocated shared libs (libbfd/libopcodes for as/ld, newer libstdc++ etc.).
export LD_LIBRARY_PATH="$SYSROOT/lib/x86_64-linux-gnu:$SYSROOT/usr/lib/x86_64-linux-gnu:$XPREFIX/lib/x86_64-linux-gnu${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
export GOTOOLCHAIN=local GOPROXY=off

# .cc sources compile via CXX (g++); Go's runtime/cgo + generated wrapper C go
# through CC, which must stay a C compiler.  CGO_LDFLAGS carries -lstdc++ for
# the final link of shim.cc's C++ objects.
# The relocated gcc driver looks for its cc1 frontend next to itself; this host
# only ships it under the system libexec path, so add that via -B.
CCFLAGS="--sysroot=$SYSROOT -B/usr/libexec/gcc/x86_64-linux-gnu/14 -fno-use-linker-plugin -I$XPREFIX/include"
export CC="${SYSROOT}/usr/bin/gcc-14 $CCFLAGS"
GXXFLAGS="--sysroot=$SYSROOT -fno-use-linker-plugin -I$XPREFIX/include"
export CXX="$GXX $GXXFLAGS"
export CGO_CFLAGS="-I$XPREFIX/include"
export CGO_LDFLAGS="-L$XPREFIX/lib/x86_64-linux-gnu -lxapian -lstdc++ \
-Wl,-rpath,$XPREFIX/lib/x86_64-linux-gnu \
-Wl,-rpath,$SYSROOT/usr/lib/x86_64-linux-gnu"

cmd="${1:-test}"
case "$cmd" in
  test)      if [ -n "${VERBOSE:-}" ]; then go test -v ./...; else go test ./...; fi ;;
  demo)      go run ./examples/basic ;;
  vet)       go vet ./... ;;
  fmt)       gofmt -l -w . ;;
  all|build) go build ./... ;;
  shimcheck) "$GXX" $GXXFLAGS -I"$XPREFIX/include" -fsyntax-only shim.cc ;;
  *)         echo "usage: $0 [test|demo|vet|fmt|all|shimcheck]" >&2; exit 2 ;;
esac
