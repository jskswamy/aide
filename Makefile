.PHONY: all build build/all install install-dev vet generate lint clean devcontainer-build help \
	libghostty-vt \
	test/unit test/unit-only test/e2e test/race test/coverage test/sandbox test/integration test/linux test/all \
	security/gosec security/vuln \
	site/serve site/build site/check

# Version metadata for `make build` — mirrors .goreleaser.yml so dev binaries
# report a meaningful version. `make install` instead delegates to goreleaser
# so the installed binary matches release artifacts exactly.
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell git log -1 --format=%cI 2>/dev/null || echo unknown)
LDFLAGS    := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(BUILD_DATE)

GOPATH_BIN := $(shell go env GOPATH)/bin
GOBIN      := $(shell pwd)/.gobin

# gosec rules excluded per .gosec.yaml (single source of truth)
GOSEC_EXCLUDE := $(shell yq -r '.exclude | keys | join(",")' .gosec.yaml 2>/dev/null)
GOSEC_SARIF   := $(if $(filter 1,$(SARIF)),-fmt sarif -out gosec-results.sarif)

# CGo + static libghostty-vt configuration
HOST_GOOS         := $(shell go env GOOS)
HOST_GOARCH       := $(shell go env GOARCH)
LIBGHOSTTY_PREFIX ?= $(CURDIR)/.cache/libghostty-vt/$(HOST_GOOS)-$(HOST_GOARCH)
LIBGHOSTTY_LIB    := $(LIBGHOSTTY_PREFIX)/lib/libghostty-vt.a
LIBGHOSTTY_HDR    := $(LIBGHOSTTY_PREFIX)/include/ghostty/vt.h
LIBGHOSTTY_PC     := $(LIBGHOSTTY_PREFIX)/lib/pkgconfig/libghostty-vt-static.pc
LIBGHOSTTY_CACHE  := $(LIBGHOSTTY_LIB) $(LIBGHOSTTY_HDR) $(LIBGHOSTTY_PC)

PKG_CONFIG_DIRS := $(LIBGHOSTTY_PREFIX)/lib/pkgconfig
ifeq ($(shell command -v pkg-config >/dev/null 2>&1 && echo yes),yes)
CGO_PKG_ENV := PKG_CONFIG_PATH=$(PKG_CONFIG_DIRS)$(if $(PKG_CONFIG_PATH),:$(PKG_CONFIG_PATH)) \
               PKG_CONFIG_PATH_FOR_TARGET=$(PKG_CONFIG_DIRS)$(if $(PKG_CONFIG_PATH_FOR_TARGET),:$(PKG_CONFIG_PATH_FOR_TARGET))
else
CGO_PKG_ENV := LIBGHOSTTY_PREFIX=$(LIBGHOSTTY_PREFIX) PKG_CONFIG=$(CURDIR)/scripts/pkg-config-libghostty.sh
endif

ifeq ($(HOST_GOOS),darwin)
ifeq ($(IN_NIX_SHELL),)
ifeq ($(SDKROOT),)
ifneq ($(wildcard /usr/bin/clang),)
CGO_CC_ENV := CC=/usr/bin/clang
endif
endif
endif
endif

CGO_ENV := CGO_ENABLED=1 $(CGO_PKG_ENV) $(CGO_CC_ENV)

help: ## Show this help
	@awk 'BEGIN {FS = ":.*?## "}; \
		/^[a-zA-Z_\/%-]+:.*?## / {printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}' \
		$(MAKEFILE_LIST)

# ── Build ─────────────────────────────────────────────────────────────────────

libghostty-vt: ## Build static libghostty-vt for the host platform
	./scripts/build-libghostty-vt.sh

$(LIBGHOSTTY_LIB):
	./scripts/build-libghostty-vt.sh

$(LIBGHOSTTY_HDR): | $(LIBGHOSTTY_LIB)
	@test -f $@ || ./scripts/build-libghostty-vt.sh

$(LIBGHOSTTY_PC): | $(LIBGHOSTTY_HDR)
	@test -f $@ || ./scripts/build-libghostty-vt.sh

all: build vet ## Build, vet, and test
	$(CGO_ENV) AIDE_E2E_BIN=$(CURDIR)/bin/aide go test -race ./...

build: $(LIBGHOSTTY_CACHE) ## Build the aide binary to bin/aide
	$(CGO_ENV) go build -ldflags "$(LDFLAGS)" -o bin/aide ./cmd/aide

build/all: $(LIBGHOSTTY_CACHE) ## Compile all non-test Go packages with CGO_ENV
	$(CGO_ENV) go build ./...

# Install via goreleaser so the binary matches release artifacts. Refuses to
# run on a dirty tree (use `make install-dev` for uncommitted iteration), and
# uses `--snapshot` automatically when HEAD is not on an exact release tag.
install: libghostty-vt ## Install via goreleaser (matches release binary exactly)
	@if ! command -v goreleaser >/dev/null 2>&1; then \
		echo "error: goreleaser not installed; see https://goreleaser.com/install/"; \
		exit 1; \
	fi
	@if [ -n "$$(git status --porcelain 2>/dev/null)" ]; then \
		echo "error: working tree is dirty; commit changes or use 'make install-dev'"; \
		exit 1; \
	fi
	@mkdir -p bin $(GOBIN) $(GOPATH_BIN)
	@snapshot_flag=""; \
	if ! git describe --exact-match --tags HEAD >/dev/null 2>&1; then \
		snapshot_flag="--snapshot"; \
	fi; \
	goreleaser build $$snapshot_flag --single-target --id $(HOST_GOOS)-$(HOST_GOARCH) --clean --output bin/aide
	install -m 0755 bin/aide $(GOBIN)/aide
	install -m 0755 bin/aide $(GOPATH_BIN)/aide
	@echo "installed: $(GOBIN)/aide, $(GOPATH_BIN)/aide"

install-dev: build ## Install quickly without goreleaser (dev iteration)
	@mkdir -p $(GOBIN) $(GOPATH_BIN)
	install -m 0755 bin/aide $(GOBIN)/aide
	install -m 0755 bin/aide $(GOPATH_BIN)/aide
	@echo "installed (dev): $(GOBIN)/aide, $(GOPATH_BIN)/aide ($(VERSION))"

# ── Test ──────────────────────────────────────────────────────────────────────

UNIT_PKGS = $(shell go list ./... | grep -v '/test/e2e$$')

test/unit: $(LIBGHOSTTY_CACHE) ## Run all tests with race detector
	$(CGO_ENV) go test -race ./...

test/unit-only: $(LIBGHOSTTY_CACHE) ## Run unit tests (excluding test/e2e) with race detector
	$(CGO_ENV) go test -race $(UNIT_PKGS)

export E2E_RUN
test/e2e: build ## Run E2E tests reusing freshly built bin/aide (optional E2E_RUN=<regex>)
	@if [ -n "$$E2E_RUN" ]; then \
		$(CGO_ENV) AIDE_E2E_BIN=$(CURDIR)/bin/aide go test -race ./test/e2e -run "$$E2E_RUN"; \
	else \
		$(CGO_ENV) AIDE_E2E_BIN=$(CURDIR)/bin/aide go test -race ./test/e2e; \
	fi

test/race: $(LIBGHOSTTY_CACHE) ## Run tests with race detector (alias for test/unit)
	$(CGO_ENV) go test -race ./...

test/coverage: $(LIBGHOSTTY_CACHE) ## Run unit tests with coverage and enforce thresholds
	$(CGO_ENV) go test -race -coverprofile=coverage.out $(UNIT_PKGS)
	@test -x $(GOBIN)/go-test-coverage || GOBIN=$(GOBIN) go install github.com/vladopajic/go-test-coverage/v2@v2.19.0
	$(GOBIN)/go-test-coverage --config .testcoverage.yml

test/sandbox: $(LIBGHOSTTY_CACHE) ## Run Linux sandbox unit tests (no integration tag)
	$(CGO_ENV) go test -race ./internal/sandbox/ -v \
		-run "TestDetect|TestCompute|TestPlatform|TestDeriveGrantedPathSet|TestDerivePortPolicy"

test/integration: $(LIBGHOSTTY_CACHE) ## Run integration tests (requires -tags integration)
	$(CGO_ENV) go test -tags integration ./...

devcontainer-build: ## Build the Linux devcontainer image
	docker build -t aide-devcontainer -f .devcontainer/Dockerfile .

test/linux: devcontainer-build  ## Run full suite inside Linux devcontainer
	@if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then \
		docker run --rm --privileged \
			-v $(PWD):/workspace -w /workspace \
			aide-devcontainer make all test/integration; \
	else \
		echo "Docker not available, skipping Linux tests"; \
	fi

test/all: all test/linux  ## Run everything: native tests + Linux container tests

# ── Quality ───────────────────────────────────────────────────────────────────

vet: $(LIBGHOSTTY_CACHE) ## Run go vet
	$(CGO_ENV) go vet ./...

generate: ## Regenerate mocks and other generated code
	go generate ./...

lint: $(LIBGHOSTTY_CACHE) ## Run golangci-lint
	@if command -v golangci-lint >/dev/null 2>&1; then \
		$(CGO_ENV) golangci-lint run ./...; \
	else \
		echo "golangci-lint not installed, skipping lint"; \
	fi

# ── Security ──────────────────────────────────────────────────────────────────

security/gosec: $(LIBGHOSTTY_CACHE) ## Run gosec scan (SARIF=1 for CI output)
	@if ! command -v gosec >/dev/null 2>&1; then \
		echo "gosec not installed, skipping security scan"; \
	elif [ -z "$(GOSEC_EXCLUDE)" ]; then \
		echo "warning: could not read .gosec.yaml (is yq installed?), running gosec without exclusions"; \
		$(CGO_ENV) gosec -exclude-dir=.worktrees $(GOSEC_SARIF) ./...; \
	else \
		$(CGO_ENV) gosec -exclude-dir=.worktrees -exclude=$(GOSEC_EXCLUDE) $(GOSEC_SARIF) ./...; \
	fi

security/vuln: $(LIBGHOSTTY_CACHE) ## Run govulncheck for known CVEs
	@if command -v govulncheck >/dev/null 2>&1; then \
		$(CGO_ENV) govulncheck ./...; \
	else \
		test -x $(GOBIN)/govulncheck || GOBIN=$(GOBIN) go install golang.org/x/vuln/cmd/govulncheck@latest; \
		$(CGO_ENV) $(GOBIN)/govulncheck ./...; \
	fi

# ── Site ──────────────────────────────────────────────────────────────────────

SITE_CMD = $(if $(shell command -v hugo 2>/dev/null),,nix develop .\#site --command )

site/serve: ## Serve the docs site locally with live reload
	$(SITE_CMD)hugo server --source site

site/build: ## Build the static docs site into site/public
	$(SITE_CMD)hugo --source site --minify --cleanDestinationDir

site/check: site/build ## Build and validate docs site and internal links
	$(SITE_CMD)./site/check.sh

# ── Utility ───────────────────────────────────────────────────────────────────

clean: ## Remove build artifacts and coverage output
	rm -rf bin/ coverage.out site/public/ site/resources/ site/.hugo_build.lock
