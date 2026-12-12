BIN_DIR := bin
GO_FILES := $(shell git ls-files '*.go')
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//' || echo "dev")
COMMIT := $(shell git rev-parse HEAD 2>/dev/null || echo "none")
DIRTY := $(shell git diff --quiet HEAD -- || echo true)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo "unknown")
GO_VERSION := $(shell go version | cut -d' ' -f3 2>/dev/null || echo "unknown")
LDFLAGS := -ldflags="-X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.dirty=$(DIRTY) -X main.buildDate=$(BUILD_DATE) -X main.goVersion=$(GO_VERSION)"
RELEASE_LDFLAGS := -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.dirty=$(DIRTY) -X main.buildDate=$(BUILD_DATE) -X main.goVersion=$(GO_VERSION)"
UNAME_S := $(shell uname -s)
CGO_BUILD_PREFIX := $(if $(filter Linux,$(UNAME_S)),CGO_ENABLED=0 ,)

GOLANGCI_LINT_VERSION := v2.12.2
GOVULNCHECK_VERSION := v1.3.0
GOIMPORTS_VERSION := v0.45.0

default: build-binaries

.PHONY: install-check-tools
install-check-tools:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	go install golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION)

.PHONY: build build-binaries build-binaries-slim build-binaries-dev mxc-launcher test test-race vet fmt fmt-check imports imports-check tidy-check lint vuln bench bench-tui bench-compare test-perf check test-scripts notices notices-check

build: build-binaries

build-binaries:
	mkdir -p $(BIN_DIR)
	$(CGO_BUILD_PREFIX)go build $(LDFLAGS) -o $(BIN_DIR)/steiner ./cmd/steiner

build-binaries-slim:
	mkdir -p $(BIN_DIR)
	$(CGO_BUILD_PREFIX)go build $(RELEASE_LDFLAGS) -trimpath -o $(BIN_DIR)/steiner ./cmd/steiner
	@case "$$(uname -s)" in \
		Darwin) echo "UPX skipped: macOS is not supported (see https://github.com/upx/upx/issues/612)" ;; \
		*) \
			command -v upx >/dev/null 2>&1 || { \
				echo "upx not installed; install with 'apt-get install upx-ucl' or 'brew install upx'"; \
				exit 1; \
			}; \
			upx -7 $(BIN_DIR)/steiner ;; \
	esac

SHA := $(shell git rev-parse --short HEAD)
build-binaries-dev:
	mkdir -p $(BIN_DIR)
	$(CGO_BUILD_PREFIX)go build -ldflags="-X main.version=dev-$(SHA) -X main.commit=$(SHA) -X main.dirty=$(DIRTY) -X main.buildDate=$(BUILD_DATE) -X main.goVersion=$(GO_VERSION)" -o $(BIN_DIR)/steiner ./cmd/steiner

# mxc-launcher extracts the pinned MXC x64 launcher for `-tags mxcembed`
# Windows builds. It is not part of `check`: it downloads a ~545 MB release zip.
# MXC_CACHE_ZIP names a cached copy of that zip; it is reused only when its
# digest matches, and written after a validated fresh download so CI can keep it
# with actions/cache.
MXC_VERSION := 1.2.0
MXC_ZIP_URL := https://github.com/microsoft/mxc/releases/download/v$(MXC_VERSION)/mxc-release-binaries.zip
MXC_ZIP_SHA256 := 0b90248f8bcf84e955ca411dd63b23892a114d5b8819d8c1506caebafa78c79f
MXC_EXE_SHA256 := 9c2b91cee2a44e11b0b34a625effdbdfc241352385f720f2b309309289425f81
MXC_LAUNCHER_DEST := internal/sandbox/mxcbin/wxc-exec.exe

mxc-launcher:
	@set -eu; \
	scratch="$$(mktemp -d)"; \
	trap 'rm -rf "$$scratch"' EXIT INT TERM; \
	zip="$$scratch/mxc-release-binaries.zip"; \
	cache="$(MXC_CACHE_ZIP)"; \
	check_zip() { printf '%s  %s\n' "$(MXC_ZIP_SHA256)" "$$1" | sha256sum -c - >/dev/null 2>&1; }; \
	if [ -n "$$cache" ] && [ -f "$$cache" ] && check_zip "$$cache"; then \
		echo "mxc-launcher: reusing cached zip $$cache"; \
		cp "$$cache" "$$zip"; \
	else \
		echo "mxc-launcher: downloading $(MXC_ZIP_URL)"; \
		curl -fL --retry 3 --retry-delay 2 -o "$$zip" "$(MXC_ZIP_URL)"; \
		if ! check_zip "$$zip"; then \
			echo "mxc-launcher: zip sha256 mismatch for $(MXC_ZIP_URL)" >&2; \
			exit 1; \
		fi; \
		if [ -n "$$cache" ]; then \
			mkdir -p "$$(dirname "$$cache")"; \
			cp "$$zip" "$$cache"; \
		fi; \
	fi; \
	unzip -l "$$zip" | grep -q '[[:space:]]x64/wxc-exec\.exe$$' || { \
		echo "mxc-launcher: x64/wxc-exec.exe not found in zip" >&2; \
		exit 1; \
	}; \
	unzip -q -j "$$zip" x64/wxc-exec.exe -d "$$scratch/extracted"; \
	printf '%s  %s\n' "$(MXC_EXE_SHA256)" "$$scratch/extracted/wxc-exec.exe" | sha256sum -c - || { \
		echo "mxc-launcher: launcher sha256 mismatch" >&2; \
		exit 1; \
	}; \
	mkdir -p "$$(dirname $(MXC_LAUNCHER_DEST))"; \
	cp "$$scratch/extracted/wxc-exec.exe" $(MXC_LAUNCHER_DEST); \
	echo "mxc-launcher: wrote $(MXC_LAUNCHER_DEST)"

# ./... skips testdata, so the wrapper fixture package is named explicitly.
test:
	go test ./... ./internal/mcp/testdata/fixtureserver

# The default 1s race-runtime exit sleep adds ~1s to every test binary and
# helper subprocess; 100ms (not 0) keeps a flush window so late race reports
# still get out. Child processes inherit it via os.Environ(). Any GORACE options
# the developer already set are preserved.
test-race:
	GORACE="$(GORACE) atexit_sleep_ms=100" go test -race ./... ./internal/mcp/testdata/fixtureserver

# ./... skips testdata, so the wrapper fixture package is named explicitly.
vet:
	go vet ./... ./internal/mcp/testdata/fixtureserver

fmt:
	gofmt -w $(GO_FILES)
	goimports -w $(GO_FILES)

fmt-check:
	@files="$$(gofmt -l $(GO_FILES))"; \
	if [ -n "$$files" ]; then \
		printf 'gofmt needs to run on:\n%s\n' "$$files"; \
		exit 1; \
	fi

imports:
	@command -v goimports >/dev/null 2>&1 || { \
		echo "missing goimports; run 'make install-check-tools'"; \
		exit 1; \
	}
	goimports -w $(GO_FILES)

imports-check:
	@command -v goimports >/dev/null 2>&1 || { \
		echo "missing goimports; run 'make install-check-tools'"; \
		exit 1; \
	}
	@files="$$(goimports -l $(GO_FILES))"; \
	if [ -n "$$files" ]; then \
		printf 'goimports needs to run on:\n%s\n' "$$files"; \
		exit 1; \
	fi

tidy-check:
	go mod tidy
	git diff --exit-code go.mod go.sum

lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "missing golangci-lint; run 'make install-check-tools'"; \
		exit 1; \
	}
	golangci-lint run ./...

vuln:
	@command -v govulncheck >/dev/null 2>&1 || { \
		echo "missing govulncheck; run 'make install-check-tools'"; \
		exit 1; \
	}
	govulncheck ./...

# THIRD_PARTY_NOTICES.md is the distribution notice inventory for the release
# binaries, which statically link third-party modules. notices-check runs in
# `check` so an inventory left stale by a go.mod change fails the build.
notices:
	go run ./cmd/gen-third-party-notices

notices-check:
	go run ./cmd/gen-third-party-notices -check

check: tidy-check
	$(MAKE) -j6 fmt-check imports-check build-binaries test-race vet lint vuln notices-check

# Separate from `check` on purpose: it is Node tooling for scripts/*.mjs, and
# CI's main Go-only path must not gain a Node dependency.
test-scripts:
	node --test scripts/diagnostics_test.mjs scripts/diagnostics_mutate_test.mjs scripts/parallel-tool-stats_test.mjs scripts/wiki-render_test.mjs scripts/compaction-bench_test.mjs scripts/compaction-bench-compare_test.mjs

# Run TUI benchmarks. Default: all suites, 1s each, single count.
# Run a specific suite: `make bench BENCH=BenchmarkKeystroke`
# Pass extra go test flags: `make bench BENCH_FLAGS="-benchtime=3x -count=3"`
# Combine: `make bench BENCH=BenchmarkView BENCH_FLAGS="-count=5"`
bench:
	go test -run=$$^ -bench=$(or $(BENCH),.) $(BENCH_FLAGS) -benchtime=$(or $(BENCHTIME),1s) -count=$(or $(COUNT),1) ./internal/tui/...

# test-perf runs the allocation-ceiling guards, the Claude request estimate
# resource guard in internal/provider, and the TUI's wall-clock headless
# harness, which are behind the perfguard build tag so their benchmark and
# real-time runs stay out of the normal test suite.
test-perf:
	go test -tags perfguard -run 'TestBenchmarkAllocationCeilings|TestHarness' -v ./internal/tui/... ./internal/agent/...
	go test -tags perfguard -run '^TestClaudeRequestEstimateResourceGuard$$' -count=1 -v ./internal/provider

# bench-tui runs the TUI benchmarks with -benchmem and a fixed benchtime,
# suitable for benchstat comparison between two runs.
bench-tui:
	go test -run=$$^ -bench=. -benchmem -benchtime=1s -count=6 ./internal/tui/...

# bench-compare runs an A/B benchstat comparison against a base git ref.
# Usage: make bench-compare BASE=<git ref> BENCH=<regex> COUNT=10 [PKG=./internal/tui] [BENCHTIME=1s] [OUT=<dir>]
# Example: make bench-compare BASE=HEAD BENCH='BenchmarkOverlay/closed/stationary' COUNT=2 BENCHTIME=100ms
bench-compare:
	./scripts/tui-bench-compare.sh

format:
	gofmt -w $(GO_FILES)
