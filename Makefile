# go-xapian build configuration.
# Everything points at the user-local toolchain assembled under ~/toolchains;
# override any of these on the make command line for a system-wide install:
#   make test SYSROOT=/usr XPREFIX=/usr GXX=/usr/bin/g++
SYSROOT  ?= $(HOME)/toolchains/root
XPREFIX  ?= $(HOME)/toolchains/xprefix/usr
GOBIN    := $(HOME)/toolchains/go/bin
GXX      ?= $(SYSROOT)/usr/bin/g++-14

export GOROOT  := $(HOME)/toolchains/go
export PATH    := $(GOBIN):$(SYSROOT)/usr/bin:$(PATH)
export LD_LIBRARY_PATH := $(SYSROOT)/lib/x86_64-linux-gnu:$(SYSROOT)/usr/lib/x86_64-linux-gnu:$(XPREFIX)/lib/x86_64-linux-gnu
export GOTOOLCHAIN := local
export GOPROXY := off

# .cc sources compile via CXX (g++); Go's runtime/cgo + wrapper C go through
# CC, which must stay a C compiler.  CGO_LDFLAGS carries -lstdc++ for linking.
# -B adds the system libexec dir where this host keeps the gcc cc1 frontend.
GXXFLAGS := --sysroot=$(SYSROOT)
export CC  := $(SYSROOT)/usr/bin/gcc-14 $(GXXFLAGS) -B/usr/libexec/gcc/x86_64-linux-gnu/14 -fno-use-linker-plugin -I$(XPREFIX)/include
export CXX := $(GXX) --sysroot=$(SYSROOT) -fno-use-linker-plugin -I$(XPREFIX)/include

export CGO_CFLAGS  := -I$(XPREFIX)/include
export CGO_LDFLAGS := -L$(XPREFIX)/lib/x86_64-linux-gnu -lxapian -lstdc++ \
	-Wl,-rpath,$(XPREFIX)/lib/x86_64-linux-gnu \
	-Wl,-rpath,$(SYSROOT)/usr/lib/x86_64-linux-gnu

.PHONY: all test demo vet fmt shimcheck

all:
	go build ./...

test:
	go test ./...

demo:
	go run ./examples/basic

vet:
	go vet ./...

fmt:
	gofmt -l -w .

# Fast C++-only syntax check of the shim (no Go involved).
shimcheck:
	$(GXX) $(GXXFLAGS) -I$(XPREFIX)/include -fsyntax-only shim.cc
