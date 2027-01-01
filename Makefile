# attn Makefile
# Conventions:
#   - `make` (no target) shows help
#   - All build output goes under ./bin
#   - The end-to-end test is gated by the e2e build tag
#   - Tool versions are pinned here

GO            ?= go
GOLANGCI_LINT ?= golangci-lint

# Every target builds with the exact toolchain go.mod's go directive names
# (downloaded once if the local default differs), so tidy output, vet's
# stdversion check and golangci-lint's type-checking match on any machine.
GO_VERSION := $(shell awk '$$1 == "go" { print $$2 }' go.mod)
export GOTOOLCHAIN := go$(GO_VERSION)

# golangci-lint must be built with a Go minor at least the go directive's,
# or it cannot type-check the standard library it is handed.
GOLANGCI_LINT_VERSION := v2.14.0

BIN_DIR       := bin

# make test-linux runs a container per architecture; amd64 is emulated on
# Apple silicon.
LINUX_ARCHS   := arm64 amd64
# The image the Linux tests run in, built from test/linux/Dockerfile, and
# the one make test-ssh-linux adds as a host, from test/linux/sshd.Dockerfile.
LINUX_IMAGE   := attn-test-linux
LINUX_CACHE   ?=
comma         := ,
SSH_IMAGE     := attn-test-sshd
# The tests make test-ssh-linux runs: each skips itself anywhere else.
SSH_TESTS     := TestAnSSHHost TestAgentsOnAnSSHHost TestOpenCodeOnAnSSHHost TestCodexOnAnSSHHost TestAntigravityOnAnSSHHost TestAgentsInAttnsOwnTmux TestABareHost TestAnExeHost TestAHostThatAsks TestAHostKeyThatChanged
# attn's own tmux: its recipe, and the executables it makes.
OWN_TMUX      := internal/runtime/tmux/own

# go test's -timeout per package. The e2e tests take about 14 minutes and
# get their own bound; make test-linux allows longer, since emulation is
# slower.
TEST_TIMEOUT       ?= 10m
E2E_TIMEOUT        ?= 25m
LINUX_TEST_TIMEOUT := 30m

VERSION       ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT        ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE          ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X github.com/samsar/attn/internal/version.Version=$(VERSION) \
	-X github.com/samsar/attn/internal/version.Commit=$(COMMIT) \
	-X github.com/samsar/attn/internal/version.Date=$(DATE)

# Cgo is left at the go command's default: the binary needs none, but
# -race does.

.DEFAULT_GOAL := help

## help: show available targets
.PHONY: help
help:
	@awk 'BEGIN {FS = ": "} /^## [a-zA-Z0-9_-]+:/ {sub(/^## /, ""); printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

## build: build attn into ./bin, and the Linux node beside it (attn-linux-amd64, attn-linux-arm64)
# Always runs go build; its cache decides what is stale. The Linux builds
# are static (no cgo) so they run on any host's libc. They are written
# first: a daemon finds them as it starts, and the first command after
# bin/attn changes replaces the daemon.
.PHONY: build
build:
	@mkdir -p $(BIN_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/attn-linux-amd64 .
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/attn-linux-arm64 .
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/attn .

## tmux-linux: rebuild the tmux attn's Linux builds carry, arm64 then amd64 (tmux-linux-<arch> for one); needs Docker
# Run after changing its Dockerfile, which pins the sources and the
# compiler: the same recipe makes the same bytes, and the tmux workflow
# fails where the repo's differ. The command is in build.sh there, so that
# workflow needn't follow this file too.
.PHONY: tmux-linux $(LINUX_ARCHS:%=tmux-linux-%)
tmux-linux: $(LINUX_ARCHS:%=tmux-linux-%)

$(LINUX_ARCHS:%=tmux-linux-%): tmux-linux-%:
	$(OWN_TMUX)/build.sh $*

## test: run unit tests under -race (no network, never the real claude), and the providers' again with the fake provider built in
.PHONY: test
test:
	$(GO) test -race -count=1 -timeout=$(TEST_TIMEOUT) ./...
	$(GO) test -race -count=1 -timeout=$(TEST_TIMEOUT) -tags=attnfake ./internal/provider/...
	$(GO) test -race -count=1 -timeout=$(TEST_TIMEOUT) -tags=attnfake -run='^TestProvidersBuiltIn$$' ./internal/api

## test-e2e: run the end-to-end test (builds attn, drives it against a fake claude)
# HOME is a folder of the tests' own. An attn they start where a harness's
# folder (~/.claude, ~/.codex, ~/.gemini, OpenCode's, or where your variables
# put them) is yours ends at once and fails its test; build one with goBuild
# there, never with go build.
.PHONY: test-e2e
test-e2e:
	$(GO) test -count=1 -tags=e2e -run '^(TestProcessesAreTheTestsOwn|TestTheProgramUnderRosetta)$$' ./internal/platform
	$(GO) test -race -count=1 -timeout=$(E2E_TIMEOUT) -tags=e2e ./test/e2e/...

## test-desktop: drive a real Ghostty on a headless desktop of the test's own; needs ghostty, sway, wtype, dbus, tmux and jq (Linux)
.PHONY: test-desktop
test-desktop:
	GO="$(GO)" test/desktop/run.sh

## test-linux: make test and make test-e2e in Linux containers, arm64 and amd64 (test-linux-<arch> for one); needs Docker
# Each container runs as its own user, with only the tree mounted,
# read-only, and builds into its own volumes (attn-test-linux-*; remove
# them with docker volume rm). --init reaps processes the tests orphan, as
# a Linux host's init does. PART="unit 1/5" or PART="e2e 2/6" runs that part
# alone (test/part.sh), as CI does, each on a machine of its own.
# LINUX_CACHE=<folder> takes its mod/ and build/ in place of the volumes; the
# container's user, 1000, has to be able to write there.
.PHONY: test-linux $(LINUX_ARCHS:%=test-linux-%)
test-linux: $(LINUX_ARCHS:%=test-linux-%)

$(LINUX_ARCHS:%=test-linux-%): test-linux-%:
	docker build --quiet --platform linux/$* --build-arg GO_VERSION=$(GO_VERSION) -t $(LINUX_IMAGE):$* test/linux
	docker run --rm --init --platform linux/$* \
		--mount type=bind,src="$(CURDIR)",dst=/src,readonly \
		--mount $(if $(LINUX_CACHE),type=bind$(comma)src="$(LINUX_CACHE)/mod",type=volume$(comma)src=attn-test-linux-gomod),dst=/home/attn/go/pkg/mod \
		--mount $(if $(LINUX_CACHE),type=bind$(comma)src="$(LINUX_CACHE)/build",type=volume$(comma)src=attn-test-linux-gocache-$*),dst=/home/attn/.cache/go-build \
		$(LINUX_IMAGE):$* $(if $(PART),test/part.sh $(PART),make test test-e2e TEST_TIMEOUT=$(LINUX_TEST_TIMEOUT) E2E_TIMEOUT=$(LINUX_TEST_TIMEOUT))

## test-remote-linux: the Mac's test daemon reaching a node in a Linux container, arm64 and amd64 (test-remote-linux-<arch> for one); needs Docker
# Uses make test-linux's image. The test builds attn and its fake Claude
# for Linux into a temporary directory, the only thing it mounts
# (read-only), and stops the container when it ends.
.PHONY: test-remote-linux $(LINUX_ARCHS:%=test-remote-linux-%)
test-remote-linux: $(LINUX_ARCHS:%=test-remote-linux-%)

$(LINUX_ARCHS:%=test-remote-linux-%): test-remote-linux-%:
	docker build --quiet --platform linux/$* --build-arg GO_VERSION=$(GO_VERSION) -t $(LINUX_IMAGE):$* test/linux
	ATTN_E2E_REMOTE_LINUX=$* $(GO) test -race -count=1 -timeout=$(TEST_TIMEOUT) -tags=e2e -run '^TestANodeInALinuxContainer$$' ./test/e2e/...

## test-ssh-linux: attn host add, agents there, upgrades, remove, logins, host keys and exe.dev's hosts against sshd containers, arm64 then amd64 (test-ssh-linux-<arch> for one); needs Docker
# The images are test/linux/sshd.Dockerfile's plain, agents, exe and password
# targets.
# The tests reach them by ssh with a key and config of their own alone,
# never ~/.ssh, mount only a fake claude built for Linux, and stop each
# container when they end. PART=1/2 runs that part alone, as CI does.
.PHONY: test-ssh-linux $(LINUX_ARCHS:%=test-ssh-linux-%)
test-ssh-linux: $(LINUX_ARCHS:%=test-ssh-linux-%)

$(LINUX_ARCHS:%=test-ssh-linux-%): test-ssh-linux-%:
	docker build --quiet --platform linux/$* --target plain -t $(SSH_IMAGE):plain-$* -f test/linux/sshd.Dockerfile test/linux
	docker build --quiet --platform linux/$* --target agents -t $(SSH_IMAGE):agents-$* -f test/linux/sshd.Dockerfile test/linux
	docker build --quiet --platform linux/$* --target exe -t $(SSH_IMAGE):exe-$* -f test/linux/sshd.Dockerfile test/linux
	docker build --quiet --platform linux/$* --target password -t $(SSH_IMAGE):password-$* -f test/linux/sshd.Dockerfile test/linux
	ATTN_E2E_SSH_LINUX=$* TEST_TIMEOUT=$(E2E_TIMEOUT) test/part.sh ssh $(or $(PART),1/1) $(SSH_TESTS)

## test-ssh-linux-systemd: the same against an sshd container with systemd as its init (privileged), arm64; needs Docker
.PHONY: test-ssh-linux-systemd
test-ssh-linux-systemd:
	docker build --quiet --platform linux/arm64 --target systemd -t $(SSH_IMAGE):systemd-arm64 -f test/linux/sshd.Dockerfile test/linux
	ATTN_E2E_SSH_SYSTEMD=arm64 $(GO) test -race -count=1 -timeout=$(E2E_TIMEOUT) -tags=e2e -run '^(TestAnSSHHostUnderSystemd|TestAgentsOnAnSSHHostUnderSystemd|TestOpenCodeOnAnSSHHostUnderSystemd|TestCodexOnAnSSHHostUnderSystemd|TestAntigravityOnAnSSHHostUnderSystemd)$$' ./test/e2e/...

## docs: copy the public pages attn mcp's docs serve into internal/docs/pages, and write its page of every command's help
# Run after changing public/ or a command's help: a test fails while a page
# differs from its source.
.PHONY: docs
docs:
	$(GO) run ./internal/docs/gen

## screenshots: render the README's screenshots from the board's test fixture (macOS, drawn in Menlo)
# Run after changing a screen the README shows; TestScreenshots in
# internal/ui/tui says which screens, and how each is set up. The images
# live with the public docs: under public/ here, at the root in the public
# repo.
IMAGES_DIR := $(if $(wildcard public),public/docs/images,docs/images)
.PHONY: screenshots
screenshots:
	$(GO) test -count=1 -run '^TestScreenshots$$' ./internal/ui/tui -args -screenshots=$(CURDIR)/$(IMAGES_DIR)

## vet: go vet, including the e2e test and the fake provider's build
.PHONY: vet
vet:
	$(GO) vet -tags=e2e,attnfake ./...

## lint: run the pinned golangci-lint
.PHONY: lint
lint:
	@$(GOLANGCI_LINT) version --short 2>/dev/null | grep -qxF '$(GOLANGCI_LINT_VERSION:v%=%)' || \
		{ echo "golangci-lint $(GOLANGCI_LINT_VERSION) required: run make tools" >&2; exit 1; }
	$(GOLANGCI_LINT) run ./...

## golangci-lint-version: print the pinned golangci-lint version
.PHONY: golangci-lint-version
golangci-lint-version:
	@echo $(GOLANGCI_LINT_VERSION)

## fmt: gofmt the tree and tidy go.mod
.PHONY: fmt
fmt:
	$(GO) fmt ./...
	$(GO) mod tidy

## tidy-check: fail if go.mod or go.sum is not tidy
.PHONY: tidy-check
tidy-check:
	$(GO) mod tidy -diff

## clean: remove build output
.PHONY: clean
clean:
	rm -rf $(BIN_DIR)

## tools: install the pinned golangci-lint into GOBIN
.PHONY: tools
tools:
	$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
