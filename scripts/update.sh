#!/usr/bin/env bash
set -euo pipefail

# LanOffice & Personal App Skills — Deterministic Self-Update Script
# Safe for Lawrence and other AI Agents to run autonomously:
#   1. Pulls latest commits (or downloads latest release if Go is unavailable)
#   2. Rebuilds `lanoffice`, `artifacts-app`, and `remote-desktop` binaries
#   3. Refreshes binary links in ~/.local/bin and ~/.lawrence/bin (when present)
#   4. Syncs ONLY the skills currently installed in ~/.lawrence/user-skills, ~/.agents/skills, and ~/.lanoffice/apps
#   5. Preserves customized `auth.json` in `app-remote-desktop` plus all user data under ~/.lanoffice/owners and ~/.lanoffice/hub
#   6. Stops any on-demand `remote-desktop` daemon (returning /rdp/ to default off state) and hot-restarts :7890 singleton if running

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

# 2. Fetch / fast-forward latest git commits (refusing to delete any non-empty non-git directory!)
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
  if [[ -e "${SRC_DIR}" ]]; then
    if [[ ! -d "${SRC_DIR}" ]] || [[ -n "$(ls -A "${SRC_DIR}" 2>/dev/null)" ]]; then
      echo "[lanoffice-update] ERROR: ${SRC_DIR} exists and is not an empty directory or git checkout. Refusing destructive clone." >&2
      exit 1
    fi
    rmdir "${SRC_DIR}"
  fi
  echo "[lanoffice-update] Cloning https://github.com/${REPO}.git into ${SRC_DIR}..."
  git clone "https://github.com/${REPO}.git" "${SRC_DIR}"
fi

# 3. Build binaries from local git source when Go is installed; fall back to prebuilt release ONLY if Go is absent
if command -v go >/dev/null 2>&1; then
  (cd "${SRC_DIR}" && GOTOOLCHAIN=auto ./scripts/build.sh)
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
  echo "[lanoffice-update] Go toolchain not installed; running prebuilt release installer..."
  LANOFFICE_REPO="${REPO}" bash "${SRC_DIR}/scripts/install.sh"
fi

# 4. Refresh ONLY currently installed skills (auto-migrating legacy `app-desk` -> `lawrence-desk`, preserving customized auth.json, and removing legacy remote-desktop app.json)
rm -rf "${STATE_DIR}/apps/remote-desktop"

LAWRENCE_CLI=""
if command -v lawrence >/dev/null 2>&1; then
  LAWRENCE_CLI="$(command -v lawrence)"
elif [[ -x "${HOME}/.local/bin/lawrence" ]]; then
  LAWRENCE_CLI="${HOME}/.local/bin/lawrence"
elif [[ -x "${HOME}/.lawrence/bin/lawrence" ]]; then
  LAWRENCE_CLI="${HOME}/.lawrence/bin/lawrence"
fi

MIGRATED_LAWRENCE_DESK=0
if [[ -d "${HOME}/.lawrence/user-skills/app-desk" ]]; then
  mkdir -p "${HOME}/.lawrence/user-skills/lawrence-desk"
  if [[ -n "${LAWRENCE_CLI}" ]]; then
    "${LAWRENCE_CLI}" skill global disable app-desk >/dev/null 2>&1 || true
  fi
  rm -rf "${HOME}/.lawrence/user-skills/app-desk"
  MIGRATED_LAWRENCE_DESK=1
fi
if [[ -d "${HOME}/.agents/skills/app-desk" ]]; then
  mkdir -p "${HOME}/.agents/skills/lawrence-desk"
  rm -rf "${HOME}/.agents/skills/app-desk"
fi
for ws_root in "${HOME}/WiseProject" "${HOME}/.lawrence/workspaces"; do
  [[ -d "${ws_root}" ]] || continue
  if [[ -d "${ws_root}/.agents/skills/app-desk" ]]; then
    mkdir -p "${ws_root}/.agents/skills/lawrence-desk"
    rm -rf "${ws_root}/.agents/skills/app-desk"
  fi
  for ws_sub in "${ws_root}"/*; do
    [[ -d "${ws_sub}/.agents/skills/app-desk" ]] || continue
    mkdir -p "${ws_sub}/.agents/skills/lawrence-desk"
    rm -rf "${ws_sub}/.agents/skills/app-desk"
  done
done

ALL_SKILLS=("lanoffice" "app-calendar" "app-subscriptions" "app-form" "lawrence-desk" "app-remote-desktop")
SYNCED_SKILLS=()

sync_skill_dir() {
  local src_skill="$1"
  local dst_skill="$2"
  local skill_name="$3"
  mkdir -p "${dst_skill}"
  if [[ -f "${src_skill}/SKILL.md" ]]; then
    cp -f "${src_skill}/SKILL.md" "${dst_skill}/SKILL.md"
  fi
  if [[ "${skill_name}" == "app-remote-desktop" ]]; then
    rm -f "${dst_skill}/app.json"
    rm -rf "${dst_skill}/ui"
    if [[ -f "${src_skill}/auth.json" && ! -f "${dst_skill}/auth.json" ]]; then
      cp "${src_skill}/auth.json" "${dst_skill}/auth.json"
      chmod 600 "${dst_skill}/auth.json" 2>/dev/null || true
    fi
    return
  fi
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
    sync_skill_dir "${SRC_SK}" "${HOME}/.lawrence/user-skills/${sk}" "${sk}"
    SYNCED_SKILLS+=("lawrence:${sk}")
  fi
  if [[ -d "${HOME}/.agents/skills/${sk}" ]]; then
    sync_skill_dir "${SRC_SK}" "${HOME}/.agents/skills/${sk}" "${sk}"
    SYNCED_SKILLS+=("agents:${sk}")
  fi
  if [[ "${sk}" != "app-remote-desktop" ]]; then
    APP_SLUG="${sk#app-}"
    if [[ "${sk}" == "lawrence-desk" ]]; then
      APP_SLUG="desk"
    fi
    if [[ -d "${STATE_DIR}/apps/${APP_SLUG}" ]]; then
      sync_skill_dir "${SRC_SK}" "${STATE_DIR}/apps/${APP_SLUG}" "${sk}"
      SYNCED_SKILLS+=("runtime:${APP_SLUG}")
    fi
  fi

  # Also refresh any existing per-workspace copies copied by Lawrence into WiseProject / workspaces
  for ws_root in "${HOME}/WiseProject" "${HOME}/.lawrence/workspaces"; do
    [[ -d "${ws_root}" ]] || continue
    if [[ -d "${ws_root}/.agents/skills/${sk}" ]]; then
      sync_skill_dir "${SRC_SK}" "${ws_root}/.agents/skills/${sk}" "${sk}"
    fi
    for ws_sub in "${ws_root}"/*; do
      [[ -d "${ws_sub}/.agents/skills/${sk}" ]] || continue
      sync_skill_dir "${SRC_SK}" "${ws_sub}/.agents/skills/${sk}" "${sk}"
    done
  done
done

if [[ "${MIGRATED_LAWRENCE_DESK}" -eq 1 && -n "${LAWRENCE_CLI}" ]]; then
  "${LAWRENCE_CLI}" skill global enable lawrence-desk >/dev/null 2>&1 || true
  echo "[lanoffice-update] Migrated installed global skill app-desk -> lawrence-desk"
fi

if [[ "${#SYNCED_SKILLS[@]}" -gt 0 ]]; then
  echo "[lanoffice-update] Synced installed skills: ${SYNCED_SKILLS[*]}"
else
  echo "[lanoffice-update] No pre-installed skill directories detected under ~/.lawrence/user-skills or ~/.agents/skills."
fi

# 5. Stop any running remote-desktop companion daemon (including legacy pre-0.7.0 instances), and hot-restart :7890 if active
if [[ -f "${STATE_DIR}/remote-desktop.pid" ]]; then
  RDP_PID="$(tr -d '[:space:]' < "${STATE_DIR}/remote-desktop.pid" || true)"
  if [[ "${RDP_PID}" =~ ^[0-9]+$ ]] && kill -0 "${RDP_PID}" >/dev/null 2>&1; then
    kill -TERM "${RDP_PID}" >/dev/null 2>&1 || true
  fi
  rm -f "${STATE_DIR}/remote-desktop.pid"
fi
if command -v pkill >/dev/null 2>&1; then
  pkill -TERM -u "$(id -u)" -f "remote-desktop serve" >/dev/null 2>&1 || true
  sleep 0.3
  pkill -KILL -u "$(id -u)" -f "remote-desktop serve" >/dev/null 2>&1 || true
fi

if [[ "${WAS_RUNNING}" -eq 1 && "${NO_RESTART}" -eq 0 ]]; then
  echo "[lanoffice-update] Restarting active LanOffice singleton daemon (preserving all Vaults & workspaces)..."
  "${BIN_DIR}/lanoffice" stop >/dev/null 2>&1 || true
  "${BIN_DIR}/lanoffice" ensure
else
  echo "[lanoffice-update] Binaries updated:"
  "${BIN_DIR}/lanoffice" version
  "${BIN_DIR}/artifacts-app" version
fi
