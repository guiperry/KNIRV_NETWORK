#!/usr/bin/env bash
# Builds the MCP Engine API binary. The GUI and Electron shell are not shipped
# from this package (C5.2), so only the Go service is built (E22).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BUILD_DIR="$ROOT/build"
mkdir -p "$BUILD_DIR"

echo "==> Building MCP Engine API..."
cd "$ROOT"
go build -o "$BUILD_DIR/mcp-engine" ./cmd/mcpengine

echo "==> Build complete!"
echo "    Binary: $BUILD_DIR/mcp-engine"
echo ""
echo "Run the API server:"
echo "  $BUILD_DIR/mcp-engine --port 9801"
