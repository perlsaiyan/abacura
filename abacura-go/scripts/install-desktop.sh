#!/usr/bin/env bash
# Install Abacura Linux desktop entry & Freedesktop hicolor app icons for the current user.
# Usage: ./abacura-go/scripts/install-desktop.sh [--exec /path/to/abacura]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
ICON_SRC="${REPO_ROOT}/assets/icons"
DESKTOP_SRC="${REPO_ROOT}/assets/linux/abacura.desktop"

XDG_DATA_HOME="${XDG_DATA_HOME:-${HOME}/.local/share}"
ICON_BASE="${XDG_DATA_HOME}/icons/hicolor"
APP_DIR="${XDG_DATA_HOME}/applications"

EXEC_BIN=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --exec)
      EXEC_BIN="$2"
      shift 2
      ;;
    *)
      echo "Usage: $0 [--exec /path/to/abacura]" >&2
      exit 1
      ;;
  esac
done

if [[ -z "${EXEC_BIN}" ]]; then
  if [[ -x "${REPO_ROOT}/abacura-go/bin/abacura" ]]; then
    EXEC_BIN="${REPO_ROOT}/abacura-go/bin/abacura"
  elif command -v abacura >/dev/null 2>&1; then
    EXEC_BIN="$(command -v abacura)"
  else
    EXEC_BIN="abacura"
  fi
fi

for sz in 16 32 64 128 256 512; do
  src="${ICON_SRC}/abacura-${sz}.png"
  if [[ -f "${src}" ]]; then
    dst_dir="${ICON_BASE}/${sz}x${sz}/apps"
    mkdir -p "${dst_dir}"
    cp -f "${src}" "${dst_dir}/abacura.png"
  fi
done

mkdir -p "${APP_DIR}"
sed \
  -e "s|^Exec=abacura$|Exec=${EXEC_BIN}|" \
  -e "s|^Exec=abacura attach$|Exec=${EXEC_BIN} attach|" \
  "${DESKTOP_SRC}" > "${APP_DIR}/abacura.desktop"
chmod 644 "${APP_DIR}/abacura.desktop"

if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -f -t "${ICON_BASE}" >/dev/null 2>&1 || true
fi
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database "${APP_DIR}" >/dev/null 2>&1 || true
fi

echo "Installed Abacura icons into ${ICON_BASE} and desktop entry into ${APP_DIR}/abacura.desktop (Exec=${EXEC_BIN})."
