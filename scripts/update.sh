#!/usr/bin/env bash
set -euo pipefail

# LanOffice & Personal App Skills — Deterministic Self-Update Script
# Safe for Lawrence and other AI Agents to run autonomously:
#   1. Pulls latest commits (or downloads latest release if Go is unavailable)
#   2. Rebuilds `lanoffice` and `artifacts-app` binaries (and `office-dist` if missing or requested)
#   3. Refreshes binary links in ~/.local/bin and ~/.lawrence/bin (when present)
#   4. Syncs ONLY the skills currently installed in ~/.lawrence/user-skills and ~/.agents/skills
#   5. Preserves all user data under ~/.lanoffice/owners and ~/.lanoffice/hub
#   6. Gracefully hot-restarts the :7890 singleton daemon if it was already running

REPO="${LANOFFICE_REPO:-ZunbaRan/lanoffice}"
SRC_DIR=""
NO_PULL=0
NO_RESTART=0
REBUILD_OFFICE=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)
      REPO="$2"
      shift 2
      ;;
    --src)
      SRC_DIR="$2"
      shift 2
      ;;
    --no-pull)
      NO_PULL=1
      shift
      ;;
    --no-restart)
      NO_RESTART=1
      shift
      ;;
    --rebuild-office)
      REBUILD_OFFICE=1
      shift
      ;;
    -h|--help)
      cat <<'EOF'
Usage: update.sh [options]

Options:
  --src <dir>         Explicit local git checkout directory to update and build
  --repo <owner/repo> GitHub repository (default: ZunbaRan/lanoffice)
  --no-pull           Skip `git pull --ff-only` and build/sync current local checkout
  --no-restart        Do not restart the running LanOffice singleton daemon
  --rebuild-office    Force rebuilding GenOffice static web renderers (web/office-dist)
  -h, --help          Show this help message
EOF
      exit 0
      ;;
    *)
      echo "[lanoffice-update] Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

BIN_DIR="${HOME}/.local/bin"
LAWRENCE_BIN_DIR="${HOME}/.lawrence/bin"
STATE_DIR="${HOME}/.lanoffice"
mkdir -p "${BIN_DIR}" "${STATE_DIR}"

resolve_symlink_checkout() {
  local bin_path="$1"
  if [[ -L "${bin_path}" ]]; then
    local target
    target="$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "${bin_path}" 2>/dev/null || true)"
    if [[ -n "${target}" ]]; then
      local cand
      cand="$(cd "$(dirname "${target}")/.." 2>/dev/null && pwd || true)"
      if [[ -n "${cand}" && -f "${cand}/go.mod" && -d "${cand}/cmd/lanoffice" ]]; then
        echo "${cand}"
        return 0
      fi
    fi
  fi
  return 1
}

# 1. Locate active git checkout if not explicitly specified
if [[ -z "${SRC_DIR}" ]]; then
  SCRIPT_SELF="${BASH_SOURCE[0]:-}"
  if [[ -n "${SCRIPT_SELF}" && -f "${SCRIPT_SELF}" ]]; then
    CAND_REPO="$(cd "$(dirname "${SCRIPT_SELF}")/.." 2>/dev/null && pwd || true)"
    if [[ -n "${CAND_REPO}" && -f "${CAND_REPO}/go.mod" && -d "${CAND_REPO}/cmd/lanoffice" ]]; then
      SRC_DIR="${CAND_REPO}"
    fi
  fi
fi

if [[ -z "${SRC_DIR}" ]]; then
  SRC_DIR="$(resolve_symlink_checkout "${LAWRENCE_BIN_DIR}/lanoffice" || resolve_symlink_checkout "${BIN_DIR}/lanoffice" || true)"
fi

if [[ -z "${SRC_DIR}" ]]; then
  SRC_DIR="${HOME}/.lanoffice-src"
fi

WAS_RUNNING=0
if [[ -x "${BIN_DIR}/lanoffice" ]] && "${BIN_DIR}/lanoffice" status >/dev/null 2>&1; then
  WAS_RUNNING=1
elif command -v lanoffice >/dev/null 2>&1 && lanoffice status >/dev/null 2>&1; then
  WAS_RUNNING=1
fi

# 2. Fetch / fast-forward latest git commits
if [[ -d "${SRC_DIR}/.git" ]]; then
  if [[ "${NO_PULL}" -eq 0 ]]; then
    if git -C "${SRC_DIR}" diff --quiet && git -C "${SRC_DIR}" diff --cached --quiet; then
      echo "[lanoffice-update] Pulling latest changes in ${SRC_DIR}..."
      git -C "${SRC_DIR}" pull --ff-only
    else
      echo "[lanoffice-update] Local checkout ${SRC_DIR} has uncommitted edits; skipping git pull and building current tree."
    fi
  fi
else
  echo "[lanoffice-update] Cloning https://github.com/${REPO}.git into ${SRC_DIR}..."
  rm -rf "${SRC_DIR}"
  git clone "https://github.com/${REPO}.git" "${SRC_DIR}"
fi

# 3. Build binaries (or fall back to prebuilt release assets if Go is unavailable or older than go.mod)
if command -v go >/dev/null 2>&1 && (cd "${SRC_DIR}" && GOTOOLCHAIN=auto ./scripts/build.sh); then
  if [[ "${REBUILD_OFFICE}" -eq 1 || ! -f "${SRC_DIR}/web/office-dist/docs/index.html" ]]; then
    if command -v node >/dev/null 2>&1 && [[ -x "${SRC_DIR}/scripts/build-office.sh" ]]; then
      echo "[lanoffice-update] Building GenOffice web renderers..."
      (cd "${SRC_DIR}" && ./scripts/build-office.sh)
    fi
  fi

  ln -sf "${SRC_DIR}/bin/lanoffice" "${BIN_DIR}/lanoffice"
  ln -sf "${SRC_DIR}/bin/artifacts-app" "${BIN_DIR}/artifacts-app"
  if [[ -x "${SRC_DIR}/bin/remote-desktop" ]]; then
    ln -sf "${SRC_DIR}/bin/remote-desktop" "${BIN_DIR}/remote-desktop"
  fi
  if [[ -d "${LAWRENCE_BIN_DIR}" ]]; then
    ln -sf "${SRC_DIR}/bin/lanoffice" "${LAWRENCE_BIN_DIR}/lanoffice"
    ln -sf "${SRC_DIR}/bin/artifacts-app" "${LAWRENCE_BIN_DIR}/artifacts-app"
    if [[ -x "${SRC_DIR}/bin/remote-desktop" ]]; then
      ln -sf "${SRC_DIR}/bin/remote-desktop" "${LAWRENCE_BIN_DIR}/remote-desktop"
    fi
  fi
  if [[ -d "${SRC_DIR}/web/office-dist" && -f "${SRC_DIR}/web/office-dist/docs/index.html" ]]; then
    rm -rf "${STATE_DIR}/office-dist"
    ln -sf "${SRC_DIR}/web/office-dist" "${STATE_DIR}/office-dist"
  fi
else
  echo "[lanoffice-update] Local Go build unavailable or failed; running prebuilt release installer..."
  LANOFFICE_REPO="${REPO}" bash "${SRC_DIR}/scripts/install.sh"
fi

# 4. Refresh ONLY currently installed skills (preserving independent skill choices)
ALL_SKILLS=("lanoffice" "app-calendar" "app-subscriptions" "app-form" "app-desk" "app-remote-desktop")
SYNCED_SKILLS=()

sync_skill_dir() {
  local src_skill="$1"
  local dst_skill="$2"
  mkdir -p "${dst_skill}"
  cp -f "${src_skill}/SKILL.md" "${dst_skill}/SKILL.md"
  if [[ -f "${src_skill}/app.json" ]]; then
    cp -f "${src_skill}/app.json" "${dst_skill}/app.json"
  fi
  if [[ -d "${src_skill}/ui" ]]; then
    rm -rf "${dst_skill}/ui"
    cp -R "${src_skill}/ui" "${dst_skill}/ui"
  fi
}

for sk in "${ALL_SKILLS[@]}"; do
  SRC_SK="${SRC_DIR}/skills/${sk}"
  [[ -d "${SRC_SK}" ]] || continue

  if [[ -d "${HOME}/.lawrence/user-skills/${sk}" ]]; then
    sync_skill_dir "${SRC_SK}" "${HOME}/.lawrence/user-skills/${sk}"
    SYNCED_SKILLS+=("lawrence:${sk}")
  fi
  if [[ -d "${HOME}/.agents/skills/${sk}" ]]; then
    sync_skill_dir "${SRC_SK}" "${HOME}/.agents/skills/${sk}"
    SYNCED_SKILLS+=("agents:${sk}")
  fi
done

if [[ "${#SYNCED_SKILLS[@]}" -gt 0 ]]; then
  echo "[lanoffice-update] Synced installed skills: ${SYNCED_SKILLS[*]}"
else
  echo "[lanoffice-update] No pre-installed skill directories detected under ~/.lawrence/user-skills or ~/.agents/skills."
fi

# 5. Hot-restart running singleton daemon so embedded UI & runtime changes take effect immediately
if [[ "${WAS_RUNNING}" -eq 1 && "${NO_RESTART}" -eq 0 ]]; then
  echo "[lanoffice-update] Restarting active LanOffice singleton daemon (preserving all Vaults & workspaces)..."
  pkill -f "remote-desktop serve" >/dev/null 2>&1 || true
  "${BIN_DIR}/lanoffice" stop >/dev/null 2>&1 || true
  "${BIN_DIR}/lanoffice" ensure
else
  echo "[lanoffice-update] Binaries updated:"
  "${BIN_DIR}/lanoffice" version
  "${BIN_DIR}/artifacts-app" version
fi
