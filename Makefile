# Aheadloop — common developer tasks. Requires Go 1.27+; e2e and demo need Docker.
VERSION ?= 0.1.0-dev
BIN     ?= bin/aheadloop
PREFIX  ?= $(HOME)/.local

.PHONY: build build-ui ui-assets install test test-short test-e2e test-ui-e2e vet demo perf clean release-candidate release-image-candidate

build:
	go build -ldflags "-X main.version=$(VERSION)" -o $(BIN) ./cmd/aheadloop

# The web UI is built with pnpm (development only) and embedded into the Go
# binary; the binary needs no Node.js at runtime.
ui-assets:
	cd frontend && pnpm install --frozen-lockfile && pnpm build
	find internal/webui/dist -mindepth 1 ! -name README.txt -exec rm -rf {} +
	cp -R frontend/dist/. internal/webui/dist/

build-ui: ui-assets build

install: build
	install -d $(PREFIX)/bin && install -m 0755 $(BIN) $(PREFIX)/bin/aheadloop

vet:
	go vet ./...
	@test -z "$$(gofmt -l cmd internal test)" || { gofmt -l cmd internal test; exit 1; }

test-short: vet
	go test -race -short ./...

test: vet
	go test -race -timeout 20m ./...

test-e2e:
	go test -count=1 -timeout 20m ./test/e2e/

# Browser end-to-end test of the live UI against a real daemon and Docker.
test-ui-e2e: build-ui
	./scripts/ui-e2e.sh

demo:
	./scripts/demo.sh

perf:
	./scripts/perf.sh

# Release artifacts (docs/releasing.md): archives, checksums, SBOMs, chart
# and an OCI image layout in dist/. Candidates are development builds; the
# release workflow adds --release on a clean tagged checkout.
RELEASE_VERSION ?= 0.1.0-alpha.2
release-candidate:
	./scripts/release-build.sh --version $(RELEASE_VERSION) --out dist/$(RELEASE_VERSION)

release-image-candidate:
	./scripts/release-image.sh --version $(RELEASE_VERSION) --out dist/$(RELEASE_VERSION)-image

clean:
	rm -f $(BIN)
