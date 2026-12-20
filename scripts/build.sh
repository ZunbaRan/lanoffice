#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

mkdir -p bin
echo "[lanoffice] Running Go test suite..."
go test ./...

echo "[lanoffice] Building single-binary CLI -> ./bin/lanoffice"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/lanoffice ./cmd/lanoffice

ls -lh ./bin/lanoffice
echo "[lanoffice] Done! Start with: ./bin/lanoffice serve --port 7890 --dir ./workspace"
