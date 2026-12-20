#!/usr/bin/env bash
set -euo pipefail

# Build GenOffice (Apache-2.0) pure-browser web renderers (docs, pdf, slides, sheets)
# into ./web/office-dist/ without requiring Electron at runtime.
#
# Usage:
#   ./scripts/build-office.sh                         # auto-clones genspark-ai/genoffice into /tmp/genoffice-src
#   GENOFFICE_SRC=/path/to/genoffice ./scripts/build-office.sh

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${ROOT_DIR}/web/office-dist"
SRC_DIR="${GENOFFICE_SRC:-/tmp/lanoffice-genoffice-src}"

if [[ ! -d "${SRC_DIR}/apps/docs" ]]; then
  echo "[lanoffice] Cloning upstream genspark-ai/genoffice (Apache-2.0) into ${SRC_DIR}..."
  git clone --depth 1 https://github.com/genspark-ai/genoffice.git "${SRC_DIR}"
fi

if [[ ! -d "${SRC_DIR}/node_modules" ]]; then
  echo "[lanoffice] Installing JS dependencies (--ignore-scripts, no Electron binary download)..."
  (cd "${SRC_DIR}" && npm install --ignore-scripts --no-audit --no-fund)
fi

mkdir -p "${OUT_DIR}"
for app in docs pdf slides sheets; do
  echo "[lanoffice] Building GenOffice web renderer: ${app} -> ${OUT_DIR}/${app}"
  (cd "${SRC_DIR}/apps/${app}" && npx vite build --config vite.renderer.config.ts --base="/office/${app}/" --outDir="${OUT_DIR}/${app}")
done

echo "[lanoffice] Done! Built static web renderers in ${OUT_DIR}:"
du -sh "${OUT_DIR}"/*
