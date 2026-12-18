# KNIRVMODELS Makefile

# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOCLEAN=$(GOCMD) clean
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod

# Driver Binary names
SERVER_BINARY=hasher-server
HOST_BINARY=hasher-host
BIN_DIR=bin

# Proto parameters
PROTO_DIR=internal/proto
PROTO_OUT=.

# eBPF parameters
EBPF_SRCS=internal/ebpf/tracer.bpf.c internal/ebpf/nonce_batcher.bpf.c
EBPF_OBJS=$(EBPF_SRCS:.c=.o)
CLANG=clang
LLVM_STRIP=llvm-strip

# CUDA compiler for the data-seeder helper; override with `make NVCC=<path>`.
NVCC ?= /usr/local/cuda-12.6/bin/nvcc
# CUDA library dir used to find libcudart when linking the data seeder, derived from the NVCC
# toolkit above; override with 'make CUDA_LIB_DIR=<path>'. libcudart.so is not in the linker's
# default search path, and cgo only finds it when the caller's environment sets CGO_LDFLAGS
# (e.g. /etc/profile.d/cuda-gorgonia.sh in login shells).
CUDA_LIB_DIR ?= $(abspath $(dir $(NVCC))/../lib64)
CUDA_LINK_FLAGS = -L$(CUDA_LIB_DIR) -Wl,-rpath,$(CUDA_LIB_DIR)


.PHONY: all build clean test proto ebpf deps help llama-build llama-clean test-llama test-harness teacher build-asic-test build-probe build-probe build-probe-v2 build-protocol-discover build-monitor build-diagnostics deploy deploy-probe deploy-probe-v2 deploy-protocol-discover deploy-monitor build-pipeline-all build-cuda-hash build-data-connector build-data-mapper build-data-encoder build-data-seeder build-data-trainer build-heart-decision-trainer build-heart-decision-wasi test-heart-decision test-head hands-build smoke-models build-knirvbase

ANTMINER_IP ?= $(shell [ -f .env ] && source .env && echo $$DEVICE_IP || echo 192.168.12.151)
ANTMINER_USER ?= root
ANTMINER_PASSWORD ?= $(shell [ -f .env ] && source .env && echo $$DEVICE_PASSWORD || echo *********)

SDK_ROOT := $(CURDIR)/toolchain/openwrt-sdk-19.07.10-ar71xx-generic_gcc-7.5.0_musl.Linux-x86_64

# CLI Binary name
CLI_BINARY_NAME := knirvmodels

# Build directory
CLI_BUILD_DIR := ./bin

# Source files
CLI_SRC_DIR := ./cmd/cli

# KNIRVLLAMA: the llama.cpp chat wrapper (./llama, its own module). It is compressed
# into pkg/knirvllama/bin and go:embed'ed there, so every build of the CLI embeds it.
LLAMA_SRC_DIR := ./llama
LLAMA_PKG_BIN := pkg/knirvllama/bin/knirvllama

# Test directories
CLI_TEST_DIRS := ./internal/cli/ui ./internal/cli/chat ./internal/client ./internal/crypto_transformer ./tests

# Build flags
GOFLAGS :=
LDFLAGS=-ldflags "-s -w"
TAGS=-tags netgo

help:
	@echo "🛡️  HASHER PoC - Development Commands"
	@echo ""
	@echo "Available targets:"
	@sed -n 's/^##//p' ${MAKEFILE_LIST} | column -t -s ':' | sed -e 's/^/ /'
	@echo ""
	@echo "Configuration:"
	@echo "  ANTMINER_IP=$(ANTMINER_IP)"
	@echo "  ANTMINER_USER=$(ANTMINER_USER)"

all: deps proto ebpf build

## proto: Generate Go code from Protocol Buffers
proto:
	@echo "Generating protobuf code..."
	@mkdir -p $(PROTO_OUT)
	protoc --go_out=$(PROTO_OUT) --go_opt=paths=source_relative \
		--go-grpc_out=$(PROTO_OUT) --go-grpc_opt=paths=source_relative \
		$(PROTO_DIR)/models/v1/*.proto

## ebpf: Compile eBPF programs
ebpf: $(EBPF_OBJS)

%.bpf.o: %.bpf.c
	@echo "Compiling eBPF program $<..."
	$(CLANG) -g -O2 -target bpf -D__TARGET_ARCH_x86 \
		-I/usr/include/bpf \
		-Iinternal/ebpf \
		-c $< -o $@
	$(LLVM_STRIP) -g $@

## generate: Generate all code (proto, ebpf, go generate)
generate: proto ebpf
	@echo "Running go generate..."
	$(GOCMD) generate ./...

## deps: Install dependencies
deps:
	@echo "Installing dependencies..."
	$(GOMOD) download
	$(GOMOD) tidy

## build-monitor: Build ASIC monitor tool with diagnostic capabilities
build-monitor:
	@echo "🔨 Building ASIC monitor tool for MIPS (static)..."
	@mkdir -p bin
	@export STAGING_DIR=$(SDK_ROOT)/staging_dir && \
	CGO_ENABLED=1 \
	CC=$(SDK_ROOT)/staging_dir/toolchain-mips_24kc_gcc-7.5.0_musl/bin/mips-openwrt-linux-musl-gcc \
	CGO_CFLAGS="-I$(SDK_ROOT)/staging_dir/target-mips_24kc_musl/usr/include" \
	CGO_LDFLAGS="-L$(SDK_ROOT)/staging_dir/target-mips_24kc_musl/usr/lib -lusb-1.0 -static" \
	GOOS=linux GOARCH=mips GOMIPS=softfloat \
	go build -ldflags '-extldflags "-static"' -o bin/monitor-mips cmd/monitor/main.go
	@echo "✅ Build complete"
	@ls -lh bin/monitor-mips

## build-monitor-diagnostics: Build monitor with diagnostics for MIPS (USB-free)
build-monitor-diagnostics:
	@echo "🔨 Building ASIC monitor diagnostics for MIPS (USB-free)..."
	@mkdir -p bin
	GOOS=linux GOARCH=mips GOMIPS=softfloat go build -ldflags "-s -w" \
		-tags "noudp" -o bin/monitor-diagnostics-mips \
		-ldflags '-X "main.DiagnosticMode=true"' cmd/monitor/main.go
	@echo "✅ Build complete"
	@ls -lh bin/monitor-diagnostics-mips

cli: llama-build
	@echo "Creating build directory..."
	@mkdir -p $(CLI_BUILD_DIR)
	@echo "Building $(CLI_BINARY_NAME) CLI Tool..."
	@go build $(GOFLAGS) -o $(CLI_BUILD_DIR)/$(CLI_BINARY_NAME) $(CLI_SRC_DIR)
	@echo "Binary created successfully at $(CLI_BUILD_DIR)/$(CLI_BINARY_NAME)"

test-cli:
	@echo "Running tests..."
	@for dir in $(CLI_TEST_DIRS); do \
		echo "Running tests in $$dir..."; \
		go test -v $$dir; \
	done

run:
	@echo "Running Hasher CLI..."
	@./bin/knirvmodels

deploy: build
	@./scripts/deploy.sh

deploy-server: build-server
	@echo "🚀 Deploying hasher-server to Antminer..."
	@sshpass -p '$(ANTMINER_PASSWORD)' scp -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		bin/hasher-server $(ANTMINER_USER)@$(ANTMINER_IP):/tmp/hasher-server
	@sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		$(ANTMINER_USER)@$(ANTMINER_IP) 'chmod +x /tmp/hasher-server'
	@echo "✅ Deployed! Run with:"
	@echo "   sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \\"
	@echo "     -o HostKeyAlgorithms=+ssh-rsa $(ANTMINER_USER)@$(ANTMINER_IP) '/tmp/hasher-server --dump-status --dump-interval 2'"

## deploy-monitor: Deploy monitor with diagnostics to ASIC device
deploy-monitor: build-monitor
	@echo "🚀 Deploying ASIC monitor to Antminer..."
	@sshpass -p '$(ANTMINER_PASSWORD)' scp -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		bin/monitor-mips $(ANTMINER_USER)@$(ANTMINER_IP):/tmp/monitor
	@sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		$(ANTMINER_USER)@$(ANTMINER_IP) 'chmod +x /tmp/monitor'
	@echo "✅ Deployed! Run with:"
	@echo "   sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \\"
	@echo "     -o HostKeyAlgorithms=+ssh-rsa $(ANTMINER_USER)@$(ANTMINER_IP) '/tmp/monitor --diagnostics'"

## deploy-monitor-diagnostics: Deploy monitor diagnostics (USB-free) to ASIC device
deploy-monitor-diagnostics: build-monitor-diagnostics
	@echo "🚀 Deploying monitor diagnostics (USB-free) to Antminer..."
	@sshpass -p '$(ANTMINER_PASSWORD)' scp -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		bin/monitor-diagnostics-mips $(ANTMINER_USER)@$(ANTMINER_IP):/tmp/monitor-diagnostics
	@sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \
		-o HostKeyAlgorithms=+ssh-rsa -o StrictHostKeyChecking=no \
		$(ANTMINER_USER)@$(ANTMINER_IP) 'chmod +x /tmp/monitor-diagnostics'
	@echo "✅ Deployed! Run with:"
	@echo "   sshpass -p '$(ANTMINER_PASSWORD)' ssh -o KexAlgorithms=+diffie-hellman-group14-sha1 \\"
	@echo "     -o HostKeyAlgorithms=+ssh-rsa $(ANTMINER_USER)@$(ANTMINER_IP) '/tmp/monitor-diagnostics --diagnostics'"

# test: Run tests
test:
	@echo "Running tests..."
	$(GOTEST) -v -race -coverprofile=coverage.txt -covermode=atomic ./...

## clean: Clean build artifacts
clean:
	@echo "Cleaning..."
	$(GOCLEAN)
	rm -rf $(BIN_DIR)
	rm -f $(EBPF_OUT)
	rm -f coverage.txt
	@echo "🧹 Cleaning build artifacts..."
	rm -rf bin/
	@echo "✅ Clean complete"

## run-server: Run the server
run-server: build-server
	@echo "Starting server..."
	sudo $(BIN_DIR)/$(SERVER_BINARY)

## run-host: Run the host
run-host: build-host
	@echo "Starting host..."
	$(BIN_DIR)/$(HOST_BINARY)

## docker-build: Build Docker image
docker-build:
	docker build -t knirvmodels:latest .

## install: Install binaries to system
install: build
	@echo "Installing binaries..."
	sudo cp $(BIN_DIR)/$(SERVER_BINARY) /usr/local/bin/
	cp $(BIN_DIR)/$(HOST_BINARY) /usr/local/bin/

## lint: Run linters
lint:
	@echo "Running linters..."
	golangci-lint run ./...

# ============================================================================
# Build targets for embedded binaries
# ============================================================================

EMBED_DIR=internal/cli/embedded/bin

## build-server-mips: Build hasher-server for MIPS (Antminer) with static linking
build-server-mips:
	@echo "🔨 Building hasher-server for MIPS (static)..."
	@mkdir -p $(BIN_DIR)
	@export STAGING_DIR=$(SDK_ROOT)/staging_dir && \
	CGO_ENABLED=1 \
	CC=$(SDK_ROOT)/staging_dir/toolchain-mips_24kc_gcc-7.5.0_musl/bin/mips-openwrt-linux-musl-gcc \
	CGO_CFLAGS="-I$(SDK_ROOT)/staging_dir/target-mips_24kc_musl/usr/include" \
	CGO_LDFLAGS="-L$(SDK_ROOT)/staging_dir/target-mips_24kc_musl/usr/lib -static" \
	GOOS=linux GOARCH=mips GOMIPS=softfloat \
	$(GOBUILD) -ldflags '-s -w -extldflags "-static"' -o $(BIN_DIR)/hasher-server-mips ./cmd/driver/hasher-server
	@echo "✅ Build complete: $(BIN_DIR)/hasher-server-mips"
	@ls -lh $(BIN_DIR)/hasher-server-mips

# New target for embedding hasher-server into hasher-host
embed-host-server-mips: build-server-mips
	@echo "Embedding hasher-server-mips into hasher-host..."
	@mkdir -p internal/host/embedded
	@cp $(BIN_DIR)/hasher-server-mips internal/host/embedded/hasher-server-mips
	@echo "✅ hasher-server-mips prepared for host embedding."

## build-host-linux-amd64: Build hasher-host for Linux x86_64
build-host-linux-amd64:
	@echo "🔨 Building hasher-host for Linux amd64..."
	@mkdir -p $(BIN_DIR) $(EMBED_DIR)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(LDFLAGS) -o $(BIN_DIR)/hasher-host-linux-amd64 ./cmd/driver/hasher-host
	@cp $(BIN_DIR)/hasher-host-linux-amd64 $(EMBED_DIR)/
	@echo "✅ Build complete: $(BIN_DIR)/hasher-host-linux-amd64"

## build-host-darwin-amd64: Build hasher-host for macOS Intel
build-host-darwin-amd64:
	@echo "🔨 Building hasher-host for macOS amd64..."
	@mkdir -p $(BIN_DIR) $(EMBED_DIR)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(LDFLAGS) -o $(BIN_DIR)/hasher-host-darwin-amd64 ./cmd/driver/hasher-host
	@cp $(BIN_DIR)/hasher-host-darwin-amd64 $(EMBED_DIR)/

## build-crypto-transformer: Build cryptographic transformer for local testing
build-crypto-transformer:
	@echo "🔐 Building cryptographic transformer..."
	@mkdir -p bin
	@go build -ldflags "-s -w" -o bin/crypto-transformer cmd/crypto_transformer/main.go
	@echo "✅ Crypto-transformer binary created at bin/crypto-transformer"
	@ls -lh bin/crypto-transformer

## train-crypto-transformer: Train cryptographic transformer model
train-crypto-transformer:
	@echo "🎯 Training cryptographic transformer..."
	@cd cmd/crypto_transformer && go run main.go --train

## run-crypto-transformer: Run cryptographic transformer demo
run-crypto-transformer:
	@echo "💬 Starting cryptographic transformer demo..."
	@./bin/crypto-transformer

## run-simple-hash: Run simple hash test
run-simple-hash:
	@echo "🧪 Starting simple hash test..."
	@./bin/simple-hash
	@echo "✅ Build complete: $(BIN_DIR)/hasher-host-darwin-amd64"

## build-host-darwin-arm64: Build hasher-host for macOS Apple Silicon
build-host-darwin-arm64:
	@echo "🔨 Building hasher-host for macOS arm64..."
	@mkdir -p $(BIN_DIR) $(EMBED_DIR)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(LDFLAGS) -o $(BIN_DIR)/hasher-host-darwin-arm64 ./cmd/driver/hasher-host
	@cp $(BIN_DIR)/hasher-host-darwin-arm64 $(EMBED_DIR)/
	@echo "✅ Build complete: $(BIN_DIR)/hasher-host-darwin-arm64"

## build-host: Build hasher-host for current platform
build-host:
	@echo "🔨 Building hasher-host for current platform..."
	@mkdir -p $(BIN_DIR)
	$(GOBUILD) $(LDFLAGS) -o $(BIN_DIR)/$(HOST_BINARY) ./cmd/driver/hasher-host
	# This copy is for CLI embedding, so it remains here
	@cp $(BIN_DIR)/hasher-host $(EMBED_DIR)/
	@echo "✅ Build complete: $(BIN_DIR)/$(HOST_BINARY)"

## build-host-all: Build hasher-host for all platforms
build-host-all: build-host-linux-amd64
	@echo "✅ All hasher-host binaries built"

## build-all: Build all binaries for embedding
build-driver: embed-host-server-mips build-host
	@echo "✅ All binaries built and ready for embedding"
	@echo "📦 Embedded binaries in: $(EMBED_DIR)"
	@ls -la $(EMBED_DIR)/

## embed-binaries: Build all and then rebuild CLI with embedded binaries
embed-binaries: build-driver
	@echo "🔨 Copying binaries to CLI embed directory..."
	@cp $(BIN_DIR)/hasher-host $(EMBED_DIR)/
	@cp $(BIN_DIR)/hasher-server-mips internal/host/embedded/hasher-server-mips
	@echo "✅ Build complete: $(BIN_DIR)/"

# ============================================================================
# Pipeline binaries build targets
# ============================================================================

PIPELINE_DIR := pipeline

## build-pipeline: Build all pipeline binaries
define build-pipeline-binary
	@echo "🔨 Building $(1) from $(2)..."
	@mkdir -p $(EMBED_DIR)
	go build -ldflags "-s -w" -o $(EMBED_DIR)/$(1) $(PIPELINE_DIR)/$(2)/cmd/$(1)
	@echo "✅ Built: $(EMBED_DIR)/$(1)"
endef

## build-data-connector: Build data connector pipeline binary
build-data-connector:
	@echo "🔨 Building data-connector from 0_DATA_CONNECTOR..."
	@mkdir -p $(EMBED_DIR)
	cd $(PIPELINE_DIR)/0_DATA_CONNECTOR && go build -ldflags "-s -w" -o ../../$(EMBED_DIR)/data-connector ./cmd/data-connector
	@echo "✅ Built: $(EMBED_DIR)/data-connector"

## build-data-mapper: Build data mapper pipeline binary
build-data-mapper:
	@echo "🔨 Building data-mapper from 1_DATA_MAPPER..."
	@mkdir -p $(EMBED_DIR)
	cd $(PIPELINE_DIR)/1_DATA_MAPPER && $(MAKE) build BIN_DIR=../../$(EMBED_DIR)
	@cp $(PIPELINE_DIR)/1_DATA_MAPPER/spacy/lib/libspacy_wrapper.so $(EMBED_DIR)/libspacy_wrapper.so
	@echo "✅ Built: $(EMBED_DIR)/data-mapper"

## build-data-encoder: Build data encoder pipeline binary
build-data-encoder:
	@echo "🔨 Building data-encoder from 2_DATA_ENCODER..."
	@mkdir -p $(EMBED_DIR)
	cd $(PIPELINE_DIR)/2_DATA_ENCODER && $(MAKE) build
	@cp $(PIPELINE_DIR)/2_DATA_ENCODER/bin/data-encoder $(EMBED_DIR)/data-encoder
	@chmod 755 $(EMBED_DIR)/data-encoder
	@echo "✅ Built: $(EMBED_DIR)/data-encoder"

## build-cuda-hash: Compile the CUDA double-SHA-256 helper the data seeder links
build-cuda-hash:
	@echo "🔨 Building libcuda_hash.so from cuda_bridge.cu..."
	@test -x "$(NVCC)" || { echo "❌ nvcc not found at $(NVCC); install CUDA or run make NVCC=<path> build-data-seeder"; exit 1; }
	@$(MAKE) -C $(PIPELINE_DIR)/3_DATA_SEEDER NVCC=$(NVCC) cuda
	@echo "✅ Built: pkg/hashing/methods/cuda/libcuda_hash.so"

## build-data-seeder: Build data seeder pipeline binary
build-data-seeder: build-cuda-hash
	@echo "🔨 Building data-seeder from 3_DATA_SEEDER..."
	@mkdir -p $(EMBED_DIR)
	@test -e "$(CUDA_LIB_DIR)/libcudart.so" || { echo "❌ libcudart.so not found in $(CUDA_LIB_DIR); install the CUDA toolkit or run make CUDA_LIB_DIR=<path> build-data-seeder"; exit 1; }
	cd $(PIPELINE_DIR)/3_DATA_SEEDER && CGO_LDFLAGS="$(strip $(CGO_LDFLAGS) $(CUDA_LINK_FLAGS))" go build -ldflags "-s -w" -o ../../$(EMBED_DIR)/data-seeder ./cmd/data-seeder
	@cp pkg/hashing/methods/cuda/libcuda_hash.so $(EMBED_DIR)/libcuda_hash.so
	@echo "✅ Built: $(EMBED_DIR)/data-seeder (+ libcuda_hash.so)"

## build-data-trainer: Build data trainer pipeline binary
build-data-trainer:
	@echo "🔨 Building data-trainer from 4_DATA_TRAINER..."
	@mkdir -p $(EMBED_DIR)
	cd $(PIPELINE_DIR)/4_DATA_TRAINER && go build -ldflags "-s -w" -o ../../$(EMBED_DIR)/data-trainer ./cmd/data-trainer
	@echo "✅ Built: $(EMBED_DIR)/data-trainer"

## build-hands-trainer: Build the HANDS trainer (stage 6; streams signed .nrv frames into pkg/hands/gpt). Output stays in pipeline/6_HANDS_TRAINER/bin, not the embed dir, and build-pipeline-all is not changed.
build-hands-trainer:
	@echo "🔨 Building hands-trainer from 6_HANDS_TRAINER..."
	@mkdir -p $(PIPELINE_DIR)/6_HANDS_TRAINER/bin
	cd $(PIPELINE_DIR)/6_HANDS_TRAINER && go build -ldflags "-s -w" -o bin/hands-trainer ./cmd/hands-trainer
	@echo "✅ Built: $(PIPELINE_DIR)/6_HANDS_TRAINER/bin/hands-trainer"

## build-heart-decision-trainer: Build the heart-decision trainer (Rust, stage 5; shares the knirv-heart-decision crate with the arena)
build-heart-decision-trainer:
	@echo "🔨 Building heart-decision-trainer from 5_HEAD_TRAINER..."
	cd $(PIPELINE_DIR)/5_HEAD_TRAINER && cargo build --release
	@mkdir -p $(EMBED_DIR)
	cp $(PIPELINE_DIR)/5_HEAD_TRAINER/target/release/heart-decision-trainer $(EMBED_DIR)/heart-decision-trainer
	@chmod 755 $(EMBED_DIR)/heart-decision-trainer
	@echo "✅ Built: $(EMBED_DIR)/heart-decision-trainer"

## build-heart-decision-wasi: Rebuild the embedded WASI module HEART runs under wazero (needs the wasm32-wasip1 rust target)
build-heart-decision-wasi:
	cd heart/decision && cargo build --release --bin heart-decision-wasi --target wasm32-wasip1 --features wasi
	cp heart/decision/target/wasm32-wasip1/release/heart-decision-wasi.wasm pkg/heart/decision/heart-decision-wasi.wasm

## test-heart-decision: heart-decision crate tests (native) + the browser-wasm golden check + the Go wazero runner tests
test-heart-decision:
	cd heart/decision && cargo test --release
	./heart/decision/scripts/golden-wasm.sh
	go test ./pkg/heart/decision/...

## test-head: deprecated alias for test-heart-decision (one release)
test-head: test-heart-decision

## hands-build: Compile the HANDS package (pure Go; no runner binary exists, so nothing is embedded or written to pkg/hands/bin)
hands-build:
	go build ./pkg/hands/... ./pkg/models/...
	go vet ./pkg/hands/...

## smoke-models: start a built daemon (BIN=path [GZ=1 if gzipped]) and check the /models/* surface
smoke-models:
	./scripts/smoke-models.sh $(BIN) $(if $(GZ),--gz,)

## test-heart-decision-trainer: Test the heart-decision trainer
test-heart-decision-trainer:
	cd $(PIPELINE_DIR)/5_HEAD_TRAINER && cargo test --release

## test-head-trainer: deprecated alias for test-heart-decision-trainer (one release)
test-head-trainer: test-heart-decision-trainer

## build-knirvbase: Build the standalone embedded KNIRVBASE service
build-knirvbase:
	@echo "🔨 Building standalone knirvbase service..."
	@mkdir -p $(EMBED_DIR)
	cd $(PIPELINE_DIR)/../../KNIRVBASE/go && go build -ldflags "-s -w" -o ../../KNIRVMODELS/internal/cli/embedded/bin/knirvbase ./cmd/node
	@echo "✅ Built: $(EMBED_DIR)/knirvbase"

## build-pipeline-all: Build all pipeline binaries
build-pipeline-all: build-data-connector build-data-mapper build-data-encoder build-data-seeder build-data-trainer build-heart-decision-wasi build-heart-decision-trainer build-knirvbase
	@echo "✅ All pipeline binaries built"
	@echo "📦 Pipeline binaries in: $(EMBED_DIR)"
	@ls -lh $(EMBED_DIR)/


## build: Build all components
build: generate build-driver build-pipeline-all cli
	@echo "✅ All components built"

## test-training: Test training functionality
test-training:
	@echo "🎯 Testing training functionality..."
	@echo "Starting hasher-host with training API..."
	@$(BIN_DIR)/$(HOST_BINARY) --port 8081 & echo $$! > $(BIN_DIR)/.test-training.pid
	@sleep 2
	@echo "Testing training API call..."
	@curl -X POST http://localhost:8081/api/v1/train \
		-H "Content-Type: application/json" \
		-d '{"epochs": 1, "learning_rate": 0.001, "batch_size": 32, "data_samples": ["test sample"]}' \
		2>/dev/null || echo "❌ Training API test failed"
	@PIDFILE=$(BIN_DIR)/.test-training.pid; \
	if [ ! -f "$$PIDFILE" ]; then echo "❌ refusing to stop: no pid file at $$PIDFILE"; exit 1; fi; \
	PID=$$(cat "$$PIDFILE"); \
	case "$$PID" in \
		''|*[!0-9]*|0*|1) echo "❌ refusing to stop: invalid pid '$$PID' in $$PIDFILE"; rm -f "$$PIDFILE"; exit 1 ;; \
	esac; \
	if kill "$$PID"; then \
		rm -f "$$PIDFILE"; echo "✅ Stopped hasher-host (pid $$PID)"; echo "✅ Training test complete"; \
	else \
		rm -f "$$PIDFILE"; echo "❌ failed to stop hasher-host (pid $$PID)"; exit 1; \
	fi

.DEFAULT_GOAL := help

## measure: build the baseline-measurement harness (three_layer_inference.md); run `bin/measure help`
measure:
	go build -o bin/measure ./cmd/measure

## test-measure: unit tests for the measurement harness
test-measure:
	go test ./cmd/measure

## llama-build: build the KNIRVLLAMA wrapper and compress it for go:embed (needed by every CLI build)
llama-build:
	@echo "Building KNIRVLLAMA binary..."
	@mkdir -p $(dir $(LLAMA_PKG_BIN))
	@rm -f $(LLAMA_PKG_BIN)
	cd $(LLAMA_SRC_DIR) && go build -ldflags "-s -w" -o $(abspath $(LLAMA_PKG_BIN)) ./cmd/llama
	@gzip -n -cf $(LLAMA_PKG_BIN) > $(LLAMA_PKG_BIN).tmp && mv $(LLAMA_PKG_BIN).tmp $(LLAMA_PKG_BIN)
	@echo "KNIRVLLAMA binary built: $(LLAMA_PKG_BIN)"

## llama-clean: remove the embedded KNIRVLLAMA binary
llama-clean:
	rm -f $(LLAMA_PKG_BIN)
	cd $(LLAMA_SRC_DIR) && go clean

## test-llama: unit tests for the KNIRVLLAMA wrapper and its process manager
test-llama:
	cd $(LLAMA_SRC_DIR) && go test ./...
	go test ./pkg/knirvllama

## test-harness: unit tests for the model harness (Colibri primary, llama.cpp fallback)
test-harness:
	go test -race ./pkg/harness ./pkg/teacher

## teacher: build the batch-job tool for the strong model (Colibri); run `bin/teacher help`
teacher:
	go build -o bin/teacher ./cmd/teacher
