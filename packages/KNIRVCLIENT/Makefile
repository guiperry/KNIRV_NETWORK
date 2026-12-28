# =============================================================================
# KNIRV Client — Makefile
#
# Native build (current platform):
#   make
#
# Cross-platform release builds — no Docker required:
#   make cross           # all platforms
#   make cross-linux     # Linux amd64 + arm64
#   make cross-darwin    # macOS Intel + Apple Silicon  (needs osxcross)
#   make cross-windows   # Windows amd64                (needs mingw-w64)
#
# One-time cross-compiler setup:
#   Linux arm64 :  sudo apt install gcc-aarch64-linux-gnu g++-aarch64-linux-gnu
#                  sudo dpkg --add-architecture arm64 && sudo apt update
#                  sudo apt install libgl-dev:arm64 libx11-dev:arm64 libxrandr-dev:arm64 \
#                                   libxxf86vm-dev:arm64 libxi-dev:arm64 libxcursor-dev:arm64 libxinerama-dev:arm64
#   macOS       :  osxcross already compiled at ~/Documents/osxcross-master
#   Windows amd64: sudo apt install gcc-mingw-w64-x86-64
#   Windows arm64: install llvm-mingw  (optional — see MINGW_ARM64_BIN below)
#
# Publish a release to Cloudflare R2 (via rclone):
#   make release         # cross-compile then upload
#   make release-upload  # upload only (binaries must already be in build/)
#
# Requires the "incline" rclone remote configured for Cloudflare R2:
#   rclone config              # S3-compatible, provider=Cloudflare
#   R2 endpoint = https://<account-id>.r2.cloudflarestorage.com
#
# One-time setup:
#   Install rclone: https://rclone.org/install/
#   rclone config → add S3-compatible remote named "incline"
#
# Dev helpers:
#   make test | vet | fmt | clean
#   make cpamp-dismantle  # remove a native CPA Manager Plus install (prompts first)
# =============================================================================

BINARY    := knirv-client
APP_ID    := com.knirv.client
BUILD_DIR := build

VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TS := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

# LDFLAGS for the native `go build` path — shell single-quotes are fine here.
LDFLAGS := -s -w \
	-X main.Version=$(VERSION) \
	-X main.GitCommit=$(COMMIT) \
	-X 'main.BuildTime=$(BUILD_TS)'

# CROSS_LDFLAGS — used by every cross-compile target.
# No shell quotes: ISO-8601 timestamps have no spaces, so none are needed.
# Quoted strings passed through cross-compiler env vars cause subtle breakage.
CROSS_LDFLAGS := -s -w \
	-X main.Version=$(VERSION) \
	-X main.GitCommit=$(COMMIT) \
	-X main.BuildTime=$(BUILD_TS)

# Windows GUI apps must suppress the console window.
WIN_LDFLAGS := $(CROSS_LDFLAGS) -H windowsgui

GO := go

# All binaries + checksums produced by `make cross`.
# windows-arm64 stays in the list so release-upload picks it up if ever built;
# the upload loop silently skips missing files.
RELEASE_FILES := \
	$(BUILD_DIR)/$(BINARY)-linux-amd64 \
	$(BUILD_DIR)/$(BINARY)-linux-arm64 \
	$(BUILD_DIR)/$(BINARY)-darwin-amd64 \
	$(BUILD_DIR)/$(BINARY)-darwin-arm64 \
	$(BUILD_DIR)/$(BINARY)-windows-amd64.exe \
	$(BUILD_DIR)/$(BINARY)-windows-arm64.exe \
	$(BUILD_DIR)/checksums.sha256

.PHONY: all build cross cross-linux cross-darwin cross-windows \
        release release-upload _check-rclone \
        clean test vet fmt checksums install help


# ---------------------------------------------------------------------------
# Native build (current OS/arch — fast iteration)
# ---------------------------------------------------------------------------
all: build

build:
	@mkdir -p $(BUILD_DIR)
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) ./cmd/client
	@echo "✓ $(BUILD_DIR)/$(BINARY)"


# ---------------------------------------------------------------------------
# Cross-platform builds
#
# CGO_CFLAGS="" CGO_LDFLAGS="" is set on every target to prevent host-system
# library paths (CUDA, OpenCV, etc.) from leaking into cross-platform links.
# Each platform's required libraries are declared via #cgo directives inside
# Fyne's source, so they are always included regardless of the env vars.
# ---------------------------------------------------------------------------

# Linux arm64 cross-compiler.  amd64 is a native build on this Linux host.
LINUX_ARM64_CC  ?= aarch64-linux-gnu-gcc
LINUX_ARM64_CXX ?= aarch64-linux-gnu-g++

# macOS — osxcross wrappers embed the SDK sysroot; Fyne's Cocoa/OpenGL
# frameworks are found automatically via their #cgo LDFLAGS directives.
# Override if your osxcross lives elsewhere:
#   make cross-darwin OSXCROSS_BIN=/path/to/osxcross/target/bin
OSXCROSS_BIN ?= $(HOME)/Documents/osxcross-master/target/bin

# Windows amd64 — mingw-w64 posix-threads variant (standard apt package).
# Windows arm64 — requires llvm-mingw: https://github.com/mstorsjo/llvm-mingw
#   make cross-windows MINGW_ARM64_BIN=/path/to/llvm-mingw/bin
MINGW_AMD64_CC  ?= x86_64-w64-mingw32-gcc-posix
MINGW_AMD64_CXX ?= x86_64-w64-mingw32-g++-posix
MINGW_ARM64_BIN ?=

cross: cross-linux cross-darwin cross-windows
	@echo "✓ Cross-compile complete — see $(BUILD_DIR)/"
	@ls -lh $(BUILD_DIR)/

cross-linux:
	@mkdir -p $(BUILD_DIR)
	@echo "→ linux/amd64 (native)…"
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
	CGO_CFLAGS="" CGO_LDFLAGS="" \
	$(GO) build -trimpath -ldflags "$(CROSS_LDFLAGS)" \
	  -o $(BUILD_DIR)/$(BINARY)-linux-amd64 ./cmd/client
	@echo "→ linux/arm64 ($(LINUX_ARM64_CC))…"
	@command -v $(LINUX_ARM64_CC) >/dev/null 2>&1 || \
	  { echo "✗ $(LINUX_ARM64_CC) not found — run: sudo apt install gcc-aarch64-linux-gnu g++-aarch64-linux-gnu"; exit 1; }
	@test -f /usr/lib/aarch64-linux-gnu/libGL.so || \
	  { echo "✗ arm64 Fyne libraries missing — run:"; \
	    echo "    sudo dpkg --add-architecture arm64 && sudo apt update"; \
	    echo "    sudo apt install libgl-dev:arm64 libx11-dev:arm64 libxrandr-dev:arm64 \\"; \
	    echo "                     libxxf86vm-dev:arm64 libxi-dev:arm64 libxcursor-dev:arm64 libxinerama-dev:arm64"; \
	    exit 1; }
	CC=$(LINUX_ARM64_CC) \
	CXX=$(LINUX_ARM64_CXX) \
	CGO_ENABLED=1 GOOS=linux GOARCH=arm64 \
	CGO_CFLAGS="" CGO_LDFLAGS="" \
	$(GO) build -trimpath -ldflags "$(CROSS_LDFLAGS)" \
	  -o $(BUILD_DIR)/$(BINARY)-linux-arm64 ./cmd/client
	@echo "✓ Linux binaries → $(BUILD_DIR)/"

cross-darwin:
	@mkdir -p $(BUILD_DIR)
	@echo "→ darwin/amd64 (osxcross o64-clang)…"
	CC=$(OSXCROSS_BIN)/o64-clang \
	CXX=$(OSXCROSS_BIN)/o64-clang++ \
	CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 \
	CGO_CFLAGS="" CGO_LDFLAGS="" \
	$(GO) build -trimpath -ldflags "$(CROSS_LDFLAGS)" \
	  -o $(BUILD_DIR)/$(BINARY)-darwin-amd64 ./cmd/client
	@echo "→ darwin/arm64 (osxcross aarch64-apple-darwin24.5-clang)…"
	CC=$(OSXCROSS_BIN)/aarch64-apple-darwin24.5-clang \
	CXX=$(OSXCROSS_BIN)/aarch64-apple-darwin24.5-clang++ \
	CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
	CGO_CFLAGS="" CGO_LDFLAGS="" \
	$(GO) build -trimpath -ldflags "$(CROSS_LDFLAGS)" \
	  -o $(BUILD_DIR)/$(BINARY)-darwin-arm64 ./cmd/client
	@echo "✓ macOS binaries → $(BUILD_DIR)/"

cross-windows:
	@mkdir -p $(BUILD_DIR)
	@echo "→ windows/amd64 (mingw-w64 posix)…"
	CC=$(MINGW_AMD64_CC) \
	CXX=$(MINGW_AMD64_CXX) \
	CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
	CGO_CFLAGS="" CGO_LDFLAGS="" \
	$(GO) build -trimpath -ldflags "$(WIN_LDFLAGS)" \
	  -o $(BUILD_DIR)/$(BINARY)-windows-amd64.exe ./cmd/client
	@if [ -n "$(MINGW_ARM64_BIN)" ]; then \
	  echo "→ windows/arm64 (llvm-mingw)…"; \
	  CC=$(MINGW_ARM64_BIN)/aarch64-w64-mingw32-clang \
	  CXX=$(MINGW_ARM64_BIN)/aarch64-w64-mingw32-clang++ \
	  CGO_ENABLED=1 GOOS=windows GOARCH=arm64 \
	  CGO_CFLAGS="" CGO_LDFLAGS="" \
	  $(GO) build -trimpath -ldflags "$(WIN_LDFLAGS)" \
	    -o $(BUILD_DIR)/$(BINARY)-windows-arm64.exe ./cmd/client; \
	else \
	  echo "⚠  windows/arm64 skipped — set MINGW_ARM64_BIN=/path/to/llvm-mingw/bin to enable"; \
	fi
	@echo "✓ Windows binary → $(BUILD_DIR)/"


# ---------------------------------------------------------------------------
# SHA-256 checksums
# ---------------------------------------------------------------------------
checksums:
	@cd $(BUILD_DIR) && sha256sum * > checksums.sha256 && echo "✓ checksums.sha256"


# ---------------------------------------------------------------------------
# Cloudflare R2 release (rclone)
# ---------------------------------------------------------------------------
# Requires rclone with an "incline" remote configured for the Cloudflare R2
# bucket: knirv/client/
#
#   rclone config        # add S3-compatible remote for Cloudflare R2
#
# The remote endpoint format is:
#   Type = S3-compatible
#   Provider = Cloudflare
#   Access Key ID = <R2-token-id>
#   Secret Access Key = <R2-token-secret>
#   Endpoint = https://<account-id>.r2.cloudflarestorage.com
#   ACL = private
#
# For rclone installation: https://rclone.org/install/

_check-rclone:
	@command -v rclone >/dev/null 2>&1 || \
	  { echo "✗ rclone not found. Install: https://rclone.org/install/"; exit 1; }
	@rclone listremotes 2>/dev/null | grep -q '^incline:' || \
	  { echo "✗ rclone remote 'incline' is not configured. Run: rclone config"; exit 1; }

# release = full cross-compile → checksum → upload
release: cross checksums release-upload

# release-upload = upload only (binaries must already exist in build/)
# Uploads each binary from the build directory to incline:knirv/client/
release-upload: _check-rclone
	@echo "→ Uploading $(BINARY) $(VERSION) binaries to incline:knirv/client/"
	@echo ""
	@for f in $(RELEASE_FILES); do \
	  if [ ! -f "$$f" ]; then \
	    echo "  ⚠ skipping $$f (not found)"; continue; fi; \
	  echo "  ↑ $$(basename $$f)"; \
	  rclone copy "$$f" "incline:knirv/client/" || exit 1; \
	done
	@echo ""
	@echo "✓ Release $(VERSION) uploaded to incline:knirv/client/"


# ---------------------------------------------------------------------------
# Dev helpers
# ---------------------------------------------------------------------------
vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

test:
	$(GO) test -race ./...

clean:
	rm -rf $(BUILD_DIR)

cpamp-dismantle:
	bash scripts/CPAMP_Dismantle.sh

install: build
	@cp $(BUILD_DIR)/$(BINARY) /usr/local/bin/$(BINARY)
	@echo "✓ Installed to /usr/local/bin/$(BINARY)"

help:
	@echo ""
	@echo "  make                  Native build for current platform"
	@echo "  make cross            All platforms (no Docker required)"
	@echo "  make cross-linux      Linux amd64 + arm64"
	@echo "                        arm64 requires: sudo apt install gcc-aarch64-linux-gnu"
	@echo "  make cross-darwin     macOS Intel + Apple Silicon (via osxcross)"
	@echo "                        Override: make cross-darwin OSXCROSS_BIN=/path/to/bin"
	@echo "                        (default: ~/Documents/osxcross-master/target/bin)"
	@echo "  make cross-windows    Windows amd64 (mingw-w64)"
	@echo "                        arm64: make cross-windows MINGW_ARM64_BIN=/path/to/llvm-mingw/bin"
	@echo "  make checksums        Generate checksums.sha256"
	@echo ""
	@echo "  make release          cross + checksums + rclone upload to R2"
	@echo "  make release-upload   upload only (binaries already in build/)"
	@echo ""
	@echo "  Release requires rclone with the 'incline' remote configured"
	@echo "  for Cloudflare R2 bucket knirv/client/."
	@echo "  One-time: rclone config (S3-compatible, provider=Cloudflare)"
	@echo "    Install rclone: https://rclone.org/install/"
	@echo ""
	@echo "  make clean            Remove build/"
	@echo "  make install          Copy native binary to /usr/local/bin"
	@echo "  make cpamp-dismantle  Remove a native CPA Manager Plus install (prompts first)"
	@echo "                        Override target dir: CPAMP_INSTALL_DIR=/path make cpamp-dismantle"
	@echo "  make test             Run unit tests"
	@echo "  make vet              Run go vet"
	@echo ""

# ---------------------------------------------------------------------------
# KNIRVARENA, embedded in the desktop client via pkg/arena (Go only).
# The Arena source is KNIRVARENA_DIR (default ../KNIRVARENA). The build reads
# the live checkout each time, so nothing is copied by hand and no sync marker
# file is kept. The build record lands in pkg/arena/dist/build-info.json.
# ---------------------------------------------------------------------------
KNIRVARENA_DIR ?= ../KNIRVARENA

.PHONY: client-arena arena-test

client-arena:
	go run ./pkg/arena/cmd/arenabuild -src "$(KNIRVARENA_DIR)" -out pkg/arena/dist
	go build ./...

arena-test:
	cd "$(KNIRVARENA_DIR)" && NODE_OPTIONS=--max-old-space-size=4096 KNIRVSDK_ROOT="$(abspath $(KNIRVARENA_DIR)/../KNIRVSDK)" npx tsc -b && NODE_OPTIONS=--max-old-space-size=4096 npx jest --config config/jest.config.cjs --coverage=false

++ Makefile	2026-12-22 12:10:30.693764964 -0500

# ---------------------------------------------------------------------------
# Command Center backend (T-659 / C3.1). Builds pkg/command/gui, then the
# backend with -tags embed, then the per-platform file under internal/cmdcenter
# picks it up via the cmdembed tag.
# ---------------------------------------------------------------------------
CC_SRC      := pkg/command
CC_BIN_DIR  := internal/cmdcenter/bin

command-gui:
	cd $(CC_SRC)/gui && npm ci && npm run build

command-backend-linux-amd64: command-gui
	@mkdir -p $(CC_BIN_DIR)
	cd $(CC_SRC) && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 $(GO) build -tags embed -trimpath -o $(abspath $(CC_BIN_DIR))/command-backend-linux-amd64 .

command-backend-linux-arm64: command-gui
	@mkdir -p $(CC_BIN_DIR)
	cd $(CC_SRC) && CGO_ENABLED=1 CC=$(LINUX_ARM64_CC) GOOS=linux GOARCH=arm64 $(GO) build -tags embed -trimpath -o $(abspath $(CC_BIN_DIR))/command-backend-linux-arm64 .

command-backend-darwin-amd64: command-gui
	@mkdir -p $(CC_BIN_DIR)
	cd $(CC_SRC) && CGO_ENABLED=1 CC=$(OSXCROSS_BIN)/o64-clang GOOS=darwin GOARCH=amd64 $(GO) build -tags embed -trimpath -o $(abspath $(CC_BIN_DIR))/command-backend-darwin-amd64 .

command-backend-darwin-arm64: command-gui
	@mkdir -p $(CC_BIN_DIR)
	cd $(CC_SRC) && CGO_ENABLED=1 CC=$(OSXCROSS_BIN)/oa64-clang GOOS=darwin GOARCH=arm64 $(GO) build -tags embed -trimpath -o $(abspath $(CC_BIN_DIR))/command-backend-darwin-arm64 .

command-backend-windows-amd64: command-gui
	@mkdir -p $(CC_BIN_DIR)
	cd $(CC_SRC) && CGO_ENABLED=1 CC=$(MINGW_AMD64_CC) GOOS=windows GOARCH=amd64 $(GO) build -tags embed -trimpath -o $(abspath $(CC_BIN_DIR))/command-backend-windows-amd64.exe .

command-backends: command-backend-linux-amd64 command-backend-linux-arm64 command-backend-darwin-amd64 command-backend-darwin-arm64 command-backend-windows-amd64
