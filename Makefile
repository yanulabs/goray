SHELL := /bin/sh

GO ?= go
BINARY := goray
BIN_DIR := bin
ROOT ?= .
ROOT_DIR := $(patsubst %/,%,$(dir $(abspath $(lastword $(MAKEFILE_LIST)))))

SKILL_NAME ?= goray
SKILL_SRC ?= .opencode/skills/$(SKILL_NAME)
SKILL_TARGET ?=
SKILL_DIR ?=
SKILL_MODE ?= copy

MCP_NAME ?= $(BINARY)
MCP_SCOPE ?= global
MCP_ARGS ?= serve
MCP_TARGET ?=
MCP_FORMAT ?=
MCP_CONFIG ?=
MCP_CWD ?=
MCP_BIN ?=
OPENCODE_CONFIG ?=
export MCP_ARGS
export MCP_CWD

ifndef VERSION
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
endif
COMMIT := $(shell git rev-parse --short=7 HEAD 2>/dev/null)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# Plain assignment (not ?=) so a C-toolchain LDFLAGS exported by the shell
# (for example Homebrew LLVM's -L/opt/homebrew/opt/llvm/lib) cannot leak into
# Go's linker flags. Command-line overrides still work:
#   make install LDFLAGS='-s -w -X main.version=dev'
LDFLAGS = -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)

CGO_ENABLED ?= 0
GORELEASER ?= goreleaser

.DEFAULT_GOAL := help

.PHONY: all build install uninstall install-skill uninstall-skill install-mcp uninstall-mcp install-all uninstall-all test test-race cover vet lint fmt fmt-check verify bench goray-check release-check release-snapshot tidy db-info clean help web-install web-dev web-typecheck web-build

define RESOLVE_BIN
	bin="$$($(GO) env GOBIN)"; \
	if [ -z "$$bin" ]; then \
		gopath="$$($(GO) env GOPATH)"; \
		bin="$${gopath%%:*}/bin"; \
	fi; \
	ext="$$($(GO) env GOEXE)"; \
	bin_path="$$bin/$(BINARY)$$ext"
endef

all: build ## Build the binary

build: ## Build $(BIN_DIR)/$(BINARY)
	@mkdir -p "$(BIN_DIR)"
	CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o "$(BIN_DIR)/$(BINARY)" "./cmd/$(BINARY)"

install: ## Install binary to GOBIN/GOPATH with version metadata
	CGO_ENABLED=$(CGO_ENABLED) $(GO) install -trimpath -ldflags '$(LDFLAGS)' "./cmd/$(BINARY)"
	@$(RESOLVE_BIN); echo "installed $$bin_path"

uninstall: ## Remove installed binary from GOBIN/GOPATH
	@set -eu; \
	$(RESOLVE_BIN); \
	if [ -e "$$bin_path" ] || [ -L "$$bin_path" ]; then \
		rm -f "$$bin_path"; \
		echo "removed $$bin_path"; \
	else \
		echo "not installed: $$bin_path"; \
	fi

install-skill: build ## Install skill interactively or via SKILL_TARGET / SKILL_DIR
	@set -eu; \
	src="$(SKILL_SRC)"; \
	case "$$src" in /*) ;; *) src="$(ROOT_DIR)/$$src" ;; esac; \
	SKILL_TARGET='$(SKILL_TARGET)' SKILL_DIR='$(SKILL_DIR)' SKILL_MODE='$(SKILL_MODE)' SKILL_NAME='$(SKILL_NAME)' \
		"$(ROOT_DIR)/$(BIN_DIR)/$(BINARY)" install skill --source "$$src"

uninstall-skill: build ## Uninstall skill interactively or via SKILL_TARGET / SKILL_DIR
	@set -eu; \
	src="$(SKILL_SRC)"; \
	case "$$src" in /*) ;; *) src="$(ROOT_DIR)/$$src" ;; esac; \
	SKILL_TARGET='$(SKILL_TARGET)' SKILL_DIR='$(SKILL_DIR)' SKILL_MODE='$(SKILL_MODE)' SKILL_NAME='$(SKILL_NAME)' \
		"$(ROOT_DIR)/$(BIN_DIR)/$(BINARY)" uninstall skill --source "$$src"

install-mcp: install ## Install binary and register MCP server in selected clients
	@set -eu; \
	$(RESOLVE_BIN); \
	runner="$$bin_path"; \
	mcp_bin="$(MCP_BIN)"; \
	if [ -n "$$mcp_bin" ]; then \
		case "$$mcp_bin" in \
			"~") mcp_bin="$(HOME)" ;; \
			"~/"*) mcp_bin="$(HOME)/$${mcp_bin#??}" ;; \
		esac; \
		bin_dir="$$(dirname "$$mcp_bin")"; \
		if [ ! -d "$$bin_dir" ]; then \
			echo "error: binary directory not found: $$bin_dir" >&2; \
			exit 1; \
		fi; \
		mcp_bin="$$(CDPATH= cd -- "$$bin_dir" && pwd)/$$(basename "$$mcp_bin")"; \
		if [ ! -x "$$mcp_bin" ]; then \
			echo "error: binary not found or not executable: $$mcp_bin (run make install)" >&2; \
			exit 1; \
		fi; \
	fi; \
	MCP_TARGET='$(MCP_TARGET)' MCP_SCOPE='$(MCP_SCOPE)' MCP_NAME='$(MCP_NAME)' MCP_ARGS='$(MCP_ARGS)' \
	MCP_CWD='$(MCP_CWD)' MCP_CONFIG='$(MCP_CONFIG)' MCP_FORMAT='$(MCP_FORMAT)' \
	MCP_BIN="$$mcp_bin" OPENCODE_CONFIG='$(OPENCODE_CONFIG)' "$$runner" install mcp

uninstall-mcp: build ## Unregister MCP server from selected clients
	@MCP_TARGET='$(MCP_TARGET)' MCP_SCOPE='$(MCP_SCOPE)' MCP_NAME='$(MCP_NAME)' MCP_ARGS='$(MCP_ARGS)' \
	MCP_CWD='$(MCP_CWD)' MCP_CONFIG='$(MCP_CONFIG)' MCP_FORMAT='$(MCP_FORMAT)' \
	OPENCODE_CONFIG='$(OPENCODE_CONFIG)' "$(ROOT_DIR)/$(BIN_DIR)/$(BINARY)" uninstall mcp

install-all: install install-skill install-mcp ## Install binary, skills, and MCP servers

uninstall-all: uninstall-mcp uninstall-skill uninstall ## Remove MCP servers, skills, and binary

test: ## Run unit tests
	$(GO) test ./...

test-race: ## Run tests with race detector (forces CGO_ENABLED=1)
	CGO_ENABLED=1 $(GO) test -count=1 -race ./...

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint
	@command -v golangci-lint >/dev/null 2>&1 || { echo "error: golangci-lint not found in PATH" >&2; exit 1; }
	golangci-lint run ./...

fmt: ## Format Go sources
	gofmt -w .

fmt-check: ## Fail if tracked Go sources are not formatted
	@out="$$(git ls-files -z -- '*.go' | xargs -0 gofmt -l)"; \
	if [ -n "$$out" ]; then \
		echo "gofmt required for:"; \
		echo "$$out"; \
		exit 1; \
	fi

cover: ## Run tests with coverage and enforce documented floors
	./scripts/check-coverage.sh

verify: fmt-check vet lint test-race cover ## Run fmt-check, vet, lint, test-race, and coverage

bench: ## Run benchmarks (index builds, cache sync/stats, report assembly, lookups)
	go test -run '^$$' -bench . -benchmem ./...

# Architecture self-check against a base ref (default: HEAD, i.e. the working
# tree). CI passes the PR base SHA. `goray rules` exits 0 even with
# violations, so its reported count is enforced here; the diff layering gate
# additionally fails only on violations new relative to the base.
GORAY_DIFF_BASE ?= HEAD

goray-check: build ## Run goray rules (0 violations) and architecture diff gates against $(GORAY_DIFF_BASE)
	@$(BIN_DIR)/$(BINARY) rules . 2>&1 >/dev/null | grep -q ': 0 violation(s)' || { echo "error: goray rules reported violations; see '$(BIN_DIR)/$(BINARY) rules .'"; exit 1; }
	$(BIN_DIR)/$(BINARY) diff $(GORAY_DIFF_BASE) --fail-on cycles,dead_code,breaking_api,undocumented_api,untested_hotspots,layering .

release-check: ## Validate the GoReleaser configuration
	@command -v "$(GORELEASER)" >/dev/null 2>&1 || { echo "error: $(GORELEASER) not found; install goreleaser v2" >&2; exit 1; }
	$(GORELEASER) check

release-snapshot: ## Build local release artifacts without publishing
	@command -v "$(GORELEASER)" >/dev/null 2>&1 || { echo "error: $(GORELEASER) not found; install goreleaser v2" >&2; exit 1; }
	$(GORELEASER) release --snapshot --clean

tidy: ## Run go mod tidy
	$(GO) mod tidy

web-install: ## Install web dependencies from the committed lockfile
	cd web && npm ci

web-dev: ## Run the Vite dev server (proxies /api to a running goray serve)
	cd web && npm run dev

web-typecheck: ## Typecheck the report frontend
	cd web && npm run typecheck

web-build: ## Typecheck and build the single-file report into internal/render/dist
	cd web && npm run typecheck && npm run build

db-info: build ## Print populated cache statistics (ROOT=$(ROOT))
	"$(BIN_DIR)/$(BINARY)" db info "$(ROOT)"

clean: ## Remove build and release output
	rm -rf "$(BIN_DIR)" dist

help: ## Show available targets and variables
	@awk 'BEGIN {FS = ":.*## "; printf "goray (version %s)\n\nTargets:\n", "$(VERSION)"} \
		/^[a-zA-Z0-9_.-]+:.*## / {printf "  %-17s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@printf '\nVariables:\n'
	@printf '  ROOT=%s\n' '$(ROOT)'
	@printf '  SKILL_TARGET=%s  (opencode|claude|codex|cursor|gemini|agents|detected|installed|all or path)\n' '$(SKILL_TARGET)'
	@printf '  SKILL_DIR=%s     (explicit destination dir; bypasses prompt)\n' '$(SKILL_DIR)'
	@printf '  SKILL_MODE=%s    (copy|link)\n' '$(SKILL_MODE)'
	@printf '  MCP_NAME=%s      (MCP server key)\n' '$(MCP_NAME)'
	@printf '  MCP_SCOPE=%s     (global|project)\n' '$(MCP_SCOPE)'
	@printf '  MCP_TARGET=%s    (opencode|claude|codex|cursor|gemini|antigravity|agents|detected|installed|all or path)\n' '$(MCP_TARGET)'
	@printf '  MCP_CONFIG=%s    (explicit config file; bypasses the prompt)\n' '$(MCP_CONFIG)'
	@printf '  MCP_FORMAT=%s    (auto|opencode|claude|codex|cursor|gemini|antigravity|agents|generic)\n' '$(MCP_FORMAT)'
	@printf '  MCP_CWD=%s       (Antigravity cwd override; fallback for $${workspaceFolder})\n' '$(MCP_CWD)'
	@printf '  MCP_ARGS=%s      (arguments passed to the MCP server)\n' '$(MCP_ARGS)'
	@printf '  MCP_BIN=%s       (binary path override; default: GOBIN/goray)\n' '$(MCP_BIN)'
	@printf '  OPENCODE_CONFIG=%s (legacy OpenCode config path override)\n' '$(OPENCODE_CONFIG)'