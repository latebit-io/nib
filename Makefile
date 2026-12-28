BIN_DIR := $(HOME)/.local/bin

# Every Go module in the repo.
MODULES := ai agent kit cmd/nib conformance

# Modules published for consumers, in dependency order.
RELEASED_MODULES := ai agent kit

.PHONY: all build clean install uninstall test fmt fmt-check comment-check install-check mod-tidy-check vet lint consumer-smoke api-check sync-memory-plugin run-nib blood blood-parity

all: build

# Compile every module, then link the binary.
build:
	@set -e; for mod in $(MODULES); do echo "build $$mod"; (cd $$mod && go build ./...); done
	cd cmd/nib && go build -o bin/nib .

install: build
	mkdir -p $(BIN_DIR)
	ln -sf $(CURDIR)/cmd/nib/bin/nib $(BIN_DIR)/nib
	@echo "Installed. Ensure $(BIN_DIR) is in PATH."

# Also removes the retired nib-code and nib-agent links.
uninstall:
	rm -f $(BIN_DIR)/nib-code $(BIN_DIR)/nib-agent $(BIN_DIR)/nib

# Leaves an exported settings folder empty; parity runs uncached.
test:
	@set -e; guard=$$(mktemp -d); trap 'rm -rf "$$guard"' EXIT; trap 'exit 130' INT; trap 'exit 143' TERM; \
	export NIB_CONFIG_DIR="$$guard"; \
	for mod in $(MODULES); do echo "test $$mod"; (cd $$mod; all=$$(go list ./...); go test -race $$(echo "$$all" | grep -v '/parity$$')); done; \
	(cd conformance && go test -race -count=1 ./parity); \
	if [ -n "$$(ls -A "$$guard")" ]; then \
		echo "Error: tests wrote into NIB_CONFIG_DIR: $$(ls -A "$$guard" | tr '\n' ' ')" >&2; exit 1; fi

fmt:
	@set -e; for mod in $(MODULES); do (cd $$mod && go fmt ./...); done

fmt-check:
	@set -e; failed=0; \
	for mod in $(MODULES); do \
		files=$$(cd $$mod && gofmt -l .); \
		if [ -n "$$files" ]; then printf 'unformatted files in %s:\n%s\n' "$$mod" "$$files"; failed=1; fi; \
	done; \
	if [ $$failed -ne 0 ]; then echo "Error: run 'make fmt'" >&2; exit 1; fi

# Fail on a comment over 10 words.
comment-check:
	@bash comment-check.sh

# Run install.sh's cases in scratch folders.
install-check:
	@sh install-check.sh

mod-tidy-check:
	@set -e; for mod in $(MODULES); do echo "tidy $$mod"; (cd $$mod && go mod tidy -diff); done

vet:
	@set -e; for mod in $(MODULES); do echo "vet $$mod"; (cd $$mod && go vet ./...); done

# Runs golangci-lint in every module.
lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "Error: golangci-lint is not installed. See https://golangci-lint.run/welcome/install/" >&2; exit 1; }
	@set -e; for mod in $(MODULES); do echo "lint $$mod"; (cd $$mod && golangci-lint run ./...); done

# Build the released modules as an external consumer does.
consumer-smoke:
	@bash consumer-smoke.sh $(RELEASED_MODULES)

# Compare the stable surface with the last release.
api-check:
	@bash api-check.sh $(RELEASED_MODULES)

clean:
	rm -f cmd/*/bin/*

# Refresh the embedded memory plugin from a demarkus checkout.
sync-memory-plugin:
	@test -d "$(DEMARKUS)/plugins/claude-code" || { echo "set DEMARKUS to a demarkus checkout"; exit 1; }
	rm -rf cmd/nib/memoryplugin
	mkdir -p cmd/nib/memoryplugin
	git -C "$(DEMARKUS)" archive HEAD plugins/claude-code | tar -x --strip-components=2 -C cmd/nib/memoryplugin
	git -C "$(DEMARKUS)" show HEAD:plugins/LICENSE > cmd/nib/memoryplugin/LICENSE
	git -C "$(DEMARKUS)" rev-parse HEAD > cmd/nib/memoryplugin.commit

# Check, test and build the Blood binary; needs Blood installed.
blood:
	@bash blood/pre-commit.sh

# Run the parity tests against the Blood binary.
blood-parity: blood
	cd conformance && NIB_BIN=$(CURDIR)/blood/bin/nib-blood go test -count=1 -timeout 2m ./parity

# Run nib from source; ARGS passes extra flags.
run-nib:
	cd cmd/nib && go run . $(ARGS)

