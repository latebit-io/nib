BIN_DIR := $(HOME)/.local/bin

# Every Go module in the repo (each has its own go.mod): the library
# modules, the binary, then the checks against the specifications.
# Per-module targets below loop over this list.
MODULES := ai agent kit cmd/nib conformance

# Modules published for external consumers, in dependency order.
# release.yml tags exactly these, in lockstep.
RELEASED_MODULES := ai agent kit

.PHONY: all build clean install uninstall test fmt fmt-check comment-check mod-tidy-check vet lint consumer-smoke api-check sync-memory-plugin run-nib

all: build

# Compile every module, then link the binary.
build:
	@set -e; for mod in $(MODULES); do echo "build $$mod"; (cd $$mod && go build ./...); done
	cd cmd/nib && go build -o bin/nib .

install: build
	mkdir -p $(BIN_DIR)
	ln -sf $(CURDIR)/cmd/nib/bin/nib $(BIN_DIR)/nib
	@echo "Installed. Ensure $(BIN_DIR) is in PATH."

# nib-code and nib-agent are retired binaries whose links older installs left.
uninstall:
	rm -f $(BIN_DIR)/nib-code $(BIN_DIR)/nib-agent $(BIN_DIR)/nib

test:
	@set -e; for mod in $(MODULES); do echo "test $$mod"; (cd $$mod && go test -race ./...); done

fmt:
	@set -e; for mod in $(MODULES); do (cd $$mod && go fmt ./...); done

fmt-check:
	@set -e; failed=0; \
	for mod in $(MODULES); do \
		files=$$(cd $$mod && gofmt -l .); \
		if [ -n "$$files" ]; then printf 'unformatted files in %s:\n%s\n' "$$mod" "$$files"; failed=1; fi; \
	done; \
	if [ $$failed -ne 0 ]; then echo "Error: run 'make fmt'" >&2; exit 1; fi

# Fail on a Go comment over 10 words.
comment-check:
	@bash comment-check.sh

mod-tidy-check:
	@set -e; for mod in $(MODULES); do echo "tidy $$mod"; (cd $$mod && go mod tidy -diff); done

vet:
	@set -e; for mod in $(MODULES); do echo "vet $$mod"; (cd $$mod && go vet ./...); done

# golangci-lint per module (each module carries its own .golangci.yml
# depguard rules). Requires golangci-lint on PATH.
lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "Error: golangci-lint is not installed. See https://golangci-lint.run/welcome/install/" >&2; exit 1; }
	@set -e; for mod in $(MODULES); do echo "lint $$mod"; (cd $$mod && golangci-lint run ./...); done

# Build the released modules as an external consumer resolves them (no
# replace). Needs network; run by CI, not by pre-commit.sh.
consumer-smoke:
	@bash consumer-smoke.sh $(RELEASED_MODULES)

# Compare the stable surface (STABILITY.md) with the last release. Needs
# apidiff on PATH and release tags; run by CI, not by pre-commit.sh.
api-check:
	@bash api-check.sh $(RELEASED_MODULES)

clean:
	rm -f cmd/*/bin/*

# Refresh the memory plugin nib embeds from a demarkus checkout's HEAD:
#   make sync-memory-plugin DEMARKUS=../demarkus
# Only tracked files are taken; the commit is recorded beside them.
sync-memory-plugin:
	@test -d "$(DEMARKUS)/plugins/claude-code" || { echo "set DEMARKUS to a demarkus checkout"; exit 1; }
	rm -rf cmd/nib/memoryplugin
	mkdir -p cmd/nib/memoryplugin
	git -C "$(DEMARKUS)" archive HEAD plugins/claude-code | tar -x --strip-components=2 -C cmd/nib/memoryplugin
	git -C "$(DEMARKUS)" show HEAD:plugins/LICENSE > cmd/nib/memoryplugin/LICENSE
	git -C "$(DEMARKUS)" rev-parse HEAD > cmd/nib/memoryplugin.commit

# Run nib from source. Pass extra flags via ARGS, e.g.:
#   make run-nib ARGS="-m 'list files' -debug"
run-nib:
	cd cmd/nib && go run . $(ARGS)

