#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

mkdir -p bin
echo "[build] Running Go test suite..."
go test ./...

echo "[build] Building lanoffice CLI -> ./bin/lanoffice"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/lanoffice ./cmd/lanoffice

echo "[build] Building artifacts-app CLI -> ./bin/artifacts-app"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/artifacts-app ./cmd/artifacts-app

ls -lh ./bin/lanoffice ./bin/artifacts-app
echo "[build] Done! Run './bin/lanoffice ensure' or './bin/artifacts-app ensure' to start the shared singleton daemon."
