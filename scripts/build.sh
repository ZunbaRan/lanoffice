#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

mkdir -p bin
echo "[build] Running Go test suite..."
go test ${GO_TEST_FLAGS:--short} ./...

echo "[build] Building lanoffice CLI -> ./bin/lanoffice"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/lanoffice ./cmd/lanoffice

echo "[build] Building artifacts-app CLI -> ./bin/artifacts-app"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/artifacts-app ./cmd/artifacts-app

echo "[build] Building remote-desktop WebRTC H.264 CLI -> ./bin/remote-desktop"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/remote-desktop ./cmd/remote-desktop

ls -lh ./bin/lanoffice ./bin/artifacts-app ./bin/remote-desktop
echo "[build] Done! Run './bin/lanoffice ensure' or './bin/artifacts-app ensure' to start the shared singleton daemon."
