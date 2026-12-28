GO ?= /usr/local/go/bin/go
ifeq ($(wildcard $(GO)),)
GO := go
endif

.PHONY: build vet test go-check ts-check check install-local validate-plugin

build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -o bin/android-use ./cmd/android-use

vet:
	$(GO) vet ./...

test:
	$(GO) test -race -v ./...

go-check: vet test build

ts-check:
	bunx tsc --noEmit
	bunx tsc -p tsconfig.test.json --noEmit
	bunx biome check src tests
	bun test

check: go-check ts-check

install-local: build
	mkdir -p $(HOME)/.local/bin
	ln -sf $(CURDIR)/bin/android-use $(HOME)/.local/bin/android-use

validate-plugin:
	agy plugin validate . --strict --json
