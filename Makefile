GO ?= go
export CGO_ENABLED := 0
export GOTOOLCHAIN := local

.PHONY: test demo vet fmt all build server

test:
	$(GO) test ./...

demo:
	$(GO) run ./examples/basic

vet:
	$(GO) vet ./...

fmt:
	gofmt -l -w .

all build:
	$(GO) build ./...

server:
	mkdir -p bin
	$(GO) build -o bin/xapian-remoteserver ./cmd/xapian-remoteserver
