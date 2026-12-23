.PHONY: build build-gui build-all run run-dev clean test lint

BINARY=mcp-engine
BUILD_DIR=build

build:
	@echo "Building Go backend..."
	go build -o $(BUILD_DIR)/$(BINARY) ./cmd/mcpengine/

build-gui:
	@echo "Building GUI..."
	cd gui && npm ci && npm run build

build-all: build build-gui

run:
	@echo "Starting server..."
	go run ./cmd/mcpengine/ --port 9801

run-dev:
	@echo "Starting backend..."
	@trap 'kill 0' EXIT; \
	go run ./cmd/mcpengine/ --port 9801 &

	@echo "Starting GUI dev server..."
	cd gui && npm run dev

test:
	@echo "Running tests..."
	go test ./... -v

lint:
	@echo "Running linters..."
	go vet ./...

clean:
	@echo "Cleaning..."
	rm -rf $(BUILD_DIR)
	rm -rf gui/dist
	rm -rf gui/node_modules

dev: run-dev
