.PHONY: install install-if-missing build check check-gen gen-types lint typecheck test dev

install:
	pnpm install --frozen-lockfile

install-if-missing:
	@if [ ! -d node_modules/.pnpm ]; then $(MAKE) install; fi

build:
	pnpm build

check: install-if-missing build lint typecheck test check-gen

# gen-types regenerates src/api/gen from the full contracts of both services.
# Go prints the contracts. It needs no network once the packages are installed.
gen-types: install-if-missing
	@library=$$(cd ../../library-manager/internal/server/rest/openapi && GOOS= GOARCH= go run ./generate -full) && \
	  releases=$$(cd ../../release-indexer/internal/rest/openapi && GOOS= GOARCH= go run ./generate -full) && \
	  printf '%s' "$$library" | pnpm exec node gen-types.mjs library && \
	  printf '%s' "$$releases" | pnpm exec node gen-types.mjs releases

# check-gen regenerates and fails if a file drifted or is not in Git. CI runs it.
check-gen: gen-types
	@git diff --exit-code -- src/api/gen && ! git ls-files --others -- src/api/gen | grep . \
	  || (echo "src/api/gen is stale; run 'make gen-types' and commit the result" && exit 1)

lint:
	pnpm lint

typecheck:
	pnpm typecheck

test:
	pnpm test

dev:
	pnpm dev
