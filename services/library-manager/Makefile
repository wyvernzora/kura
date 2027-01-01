GO_PACKAGES := ./...
GOFMT_DIRS := cmd internal pkg

# VERSION stamps the kura binary via -ldflags="-X main.Version=...".
# Defaults to `git describe` (tag-based, falls back to short SHA on an
# untagged checkout) so dev builds carry a meaningful identifier without
# needing a manual override. Tagged releases get the literal tag, e.g.
# "v0.5.1"; mid-development checkouts get something like
# "v0.5.1-3-g35093c0" or "v0.5.1-3-g35093c0-dirty". CI/release builds
# can pass `VERSION=v0.5.1` explicitly.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_LDFLAGS := -s -w -X main.Version=$(VERSION)

# golangci-lint replaces the prior gopls-check workflow. Resolution
# order: PATH first, then $GOBIN, then $GOPATH/bin so a `go install`
# without exporting GOBIN still finds the binary.
GOLANGCI_LINT ?= $(shell if command -v golangci-lint >/dev/null 2>&1; then \
		command -v golangci-lint; \
	else \
		GOBIN=$$(go env GOBIN); GOPATH=$$(go env GOPATH); \
		if [ -n "$$GOBIN" ] && [ -x "$$GOBIN/golangci-lint" ]; then \
			printf "%s/golangci-lint" "$$GOBIN"; \
		elif [ -x "$$GOPATH/bin/golangci-lint" ]; then \
			printf "%s/bin/golangci-lint" "$$GOPATH"; \
		fi; \
	fi)

DEVSERVER_IMAGE      ?= kura-devserver
REST_DEV_PORT        ?= 8080

.PHONY: build check check-gen fmt gen-openapi gen-ts gen-types install lint test vet devserver-build devserver-run

build: gen-openapi
	go build -trimpath -ldflags='$(GO_LDFLAGS)' -o bin/kura-library-manager ./cmd/kura-library-manager

# gen-types regenerates the Go wire types in pkg/api/wire.gen.go from the full
# YAML contract. Names and Go types are set in tools/oapi-codegen. The generator
# has its own go.mod there, so that it does not raise versions the service links.
gen-types:
	@contract=$$(cd internal/server/rest/openapi && GOOS= GOARCH= go run ./generate -full) && \
	  printf '%s' "$$contract" | \
	  GOOS= GOARCH= GOWORK=off go tool -modfile=tools/oapi-codegen/go.mod oapi-codegen \
	  -config tools/oapi-codegen/config.yaml /dev/stdin

# gen-ts regenerates ../gateway/web/src/api/types.gen.ts from pkg/api.
# The wrapper at tools/tygo runs tygo and post-processes the closed
# string-enum aliases (Status, ListStatus, ScanStatus) into TS literal
# unions — tygo emits them as `= string` otherwise.
gen-ts: gen-types
	cd tools/tygo && go run .
	cd ../gateway/web && pnpm exec biome check --write src/api/types.gen.ts >/dev/null

# gen-openapi generates the OpenAPI document the service embeds from the YAML
# contract. It is not committed. The generator runs on this host, so a target
# platform set for the build must not reach it.
gen-openapi:
	GOOS= GOARCH= go generate ./internal/server/rest/openapi

# check-gen regenerates and fails if a committed file drifted. CI runs it, so
# a changed contract or response type without `make gen-ts` fails there.
check-gen: gen-ts
	@git diff --exit-code -- pkg/api/wire.gen.go ../gateway/web/src/api/types.gen.ts \
	  || (echo "generated types are stale; run 'make gen-ts' and commit the result" && exit 1)

install: build
	go install -trimpath -ldflags='$(GO_LDFLAGS)' ./cmd/kura-library-manager

fmt:
	gofmt -w $(GOFMT_DIRS)

vet:
	go vet $(GO_PACKAGES)

lint:
	@if [ -z "$(GOLANGCI_LINT)" ]; then \
		echo "golangci-lint not found. Install it with: go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest"; \
		exit 127; \
	fi
	$(GOLANGCI_LINT) run $(GO_PACKAGES)

test:
	go test $(GO_PACKAGES)

check: fmt vet lint test build check-gen

# Hot-reload dev container for the REST service.
# See tools/devserver/README.md for usage.
devserver-build:
	docker build -f tools/devserver/Dockerfile -t $(DEVSERVER_IMAGE) .

devserver-run:
	@if [ -n "$(KURA_LIBRARY_ROOT)" ] && [ ! -d "$(KURA_LIBRARY_ROOT)" ]; then \
		echo "KURA_LIBRARY_ROOT=$(KURA_LIBRARY_ROOT) does not exist; create it or unset to use the ephemeral container library"; \
		exit 1; \
	fi
	@if [ -n "$(KURA_INBOX_ROOT)" ] && [ ! -d "$(KURA_INBOX_ROOT)" ]; then \
		echo "KURA_INBOX_ROOT=$(KURA_INBOX_ROOT) does not exist; create it or unset to skip the inbox mount"; \
		exit 1; \
	fi
	docker run --rm -it \
		-p 127.0.0.1:$(REST_DEV_PORT):8080 \
		-v "$(CURDIR):/src" \
		$(if $(KURA_LIBRARY_ROOT),-v "$(KURA_LIBRARY_ROOT):/mnt/library") \
		$(if $(KURA_INBOX_ROOT),-v "$(KURA_INBOX_ROOT):/mnt/inbox") \
		$(if $(KURA_TVDB_KEY),-e KURA_TVDB_KEY="$(KURA_TVDB_KEY)") \
		$(if $(KURA_DEV_STUBS),-e KURA_DEV_STUBS="$(KURA_DEV_STUBS)") \
		$(DEVSERVER_IMAGE)
