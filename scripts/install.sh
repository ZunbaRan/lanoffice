#!/usr/bin/env bash
set -euo pipefail

# LanOffice fast cross-platform installer (macOS & Linux, amd64 & arm64)
# Downloads prebuilt static binaries + GenOffice web renderers from GitHub Releases,
# falling back to building from source only if prebuilt assets are unavailable.

REPO="${LANOFFICE_REPO:-ZunbaRan/lanoffice}"
VERSION_TAG="${LANOFFICE_VERSION:-latest}"
BIN_DIR="${HOME}/.local/bin"
STATE_DIR="${HOME}/.lanoffice"

OS_RAW="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH_RAW="$(uname -m)"

case "${OS_RAW}" in
  darwin) OS="darwin" ;;
  linux)  OS="linux" ;;
  *)
    echo "[lanoffice] Unsupported OS: ${OS_RAW}" >&2
    exit 1
    ;;
esac

case "${ARCH_RAW}" in
  x86_64|amd64)  ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "[lanoffice] Unsupported architecture: ${ARCH_RAW}" >&2
    exit 1
    ;;
esac

if [[ "${VERSION_TAG}" == "latest" ]]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION_TAG}"
fi

mkdir -p "${BIN_DIR}" "${STATE_DIR}" "${HOME}/.agents/skills/lanoffice"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "[lanoffice] Installing prebuilt binaries (${OS}/${ARCH}) from ${REPO} (${VERSION_TAG})..."
NEED_OFFICE_DIST=1
if [[ -f "${STATE_DIR}/office-dist/docs/index.html" && "${FORCE_OFFICE_DIST:-0}" != "1" ]]; then
  NEED_OFFICE_DIST=0
fi
if curl -fsSL "${BASE_URL}/lanoffice-${OS}-${ARCH}" -o "${TMP_DIR}/lanoffice" \
   && curl -fsSL "${BASE_URL}/artifacts-app-${OS}-${ARCH}" -o "${TMP_DIR}/artifacts-app" \
   && { [[ "${NEED_OFFICE_DIST}" -eq 0 ]] || curl -fsSL "${BASE_URL}/lanoffice-office-dist.tar.gz" -o "${TMP_DIR}/office-dist.tar.gz"; }; then
  chmod +x "${TMP_DIR}/lanoffice" "${TMP_DIR}/artifacts-app"
  rm -f "${BIN_DIR}/lanoffice" "${BIN_DIR}/artifacts-app"
  mv "${TMP_DIR}/lanoffice" "${BIN_DIR}/lanoffice"
  mv "${TMP_DIR}/artifacts-app" "${BIN_DIR}/artifacts-app"
  if curl -fsSL "${BASE_URL}/remote-desktop-${OS}-${ARCH}" -o "${TMP_DIR}/remote-desktop" 2>/dev/null; then
    chmod +x "${TMP_DIR}/remote-desktop"
    rm -f "${BIN_DIR}/remote-desktop"
    mv "${TMP_DIR}/remote-desktop" "${BIN_DIR}/remote-desktop"
  fi
  if [[ -d "${HOME}/.lawrence/bin" ]]; then
    ln -sf "${BIN_DIR}/lanoffice" "${HOME}/.lawrence/bin/lanoffice"
    ln -sf "${BIN_DIR}/artifacts-app" "${HOME}/.lawrence/bin/artifacts-app"
    [[ -x "${BIN_DIR}/remote-desktop" ]] && ln -sf "${BIN_DIR}/remote-desktop" "${HOME}/.lawrence/bin/remote-desktop"
  fi

  if [[ "${NEED_OFFICE_DIST}" -eq 1 ]]; then
    rm -rf "${STATE_DIR}/office-dist"
    mkdir -p "${STATE_DIR}/office-dist"
    tar -xzf "${TMP_DIR}/office-dist.tar.gz" -C "${STATE_DIR}/office-dist"
  fi

  curl -fsSL "https://raw.githubusercontent.com/${REPO}/main/skills/lanoffice/SKILL.md" \
    -o "${HOME}/.agents/skills/lanoffice/SKILL.md" || true

  echo "[lanoffice] Installed successfully:"
  "${BIN_DIR}/lanoffice" version
  exit 0
fi

echo "[lanoffice] Prebuilt assets not found; falling back to source build..."
SRC_DIR="${HOME}/.lanoffice-src"
if [[ -d "${SRC_DIR}/.git" ]]; then
  git -C "${SRC_DIR}" pull --ff-only
else
  rm -rf "${SRC_DIR}"
  git clone "https://github.com/${REPO}.git" "${SRC_DIR}"
fi
cd "${SRC_DIR}"
./scripts/build.sh
./scripts/build-office.sh
ln -sf "${SRC_DIR}/bin/lanoffice" "${BIN_DIR}/lanoffice"
ln -sf "${SRC_DIR}/bin/artifacts-app" "${BIN_DIR}/artifacts-app"
[[ -x "${SRC_DIR}/bin/remote-desktop" ]] && ln -sf "${SRC_DIR}/bin/remote-desktop" "${BIN_DIR}/remote-desktop"
if [[ -d "${HOME}/.lawrence/bin" ]]; then
  ln -sf "${SRC_DIR}/bin/lanoffice" "${HOME}/.lawrence/bin/lanoffice"
  ln -sf "${SRC_DIR}/bin/artifacts-app" "${HOME}/.lawrence/bin/artifacts-app"
  [[ -x "${SRC_DIR}/bin/remote-desktop" ]] && ln -sf "${SRC_DIR}/bin/remote-desktop" "${HOME}/.lawrence/bin/remote-desktop"
fi
rm -rf "${STATE_DIR}/office-dist" && ln -sf "${SRC_DIR}/web/office-dist" "${STATE_DIR}/office-dist"
cp "${SRC_DIR}/skills/lanoffice/SKILL.md" "${HOME}/.agents/skills/lanoffice/SKILL.md"
"${BIN_DIR}/lanoffice" version
