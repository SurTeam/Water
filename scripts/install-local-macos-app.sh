#!/usr/bin/env bash
set -euo pipefail

# Build, SurTeam-sign, and atomically install Water.app locally on macOS
# without going through GitHub Releases. Existing water-server and water-pty
# sessions stay alive across the app bundle replacement.
#
# Usage:
#   bash scripts/install-local-macos-app.sh [--relaunch] [--skip-build]
#
# Environment:
#   WATER_APP_VARIANT   release (default) or dev
#   WATER_APP_VERSION   product version (default: VERSION)
#   WATER_PYTHON        Python 3 interpreter (used by the build and GUI discovery)
#   CODESIGN_IDENTITY   explicit codesign identity (default: auto-detect SurTeamCode)
#   INSTALL_DIR         target Applications directory (default: /Applications)

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"

for extra_bin in /opt/homebrew/bin /usr/local/bin; do
  if [[ -d "$extra_bin" && ":$PATH:" != *":$extra_bin:"* ]]; then
    PATH="$extra_bin:$PATH"
  fi
done
export PATH

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: local macOS installation must run on macOS" >&2
  exit 1
fi

relaunch=0
skip_build=0
for arg in "$@"; do
  case "$arg" in
    --relaunch) relaunch=1 ;;
    --skip-build) skip_build=1 ;;
    -h|--help)
      sed -n '4,17p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "error: unknown option $arg" >&2
      exit 1
      ;;
  esac
done

variant="${WATER_APP_VARIANT:-release}"
case "$variant" in
  release)
    app_name="Water"
    bundle_id="dev.water.terminal"
    gui_binary="water"
    ;;
  dev)
    app_name="Water Dev"
    bundle_id="dev.water.terminal.dev"
    gui_binary="water-dev"
    ;;
  *)
    echo "error: WATER_APP_VARIANT must be release or dev" >&2
    exit 1
    ;;
esac

install_dir="${INSTALL_DIR:-/Applications}"
target_app="${install_dir}/${app_name}.app"
built_app="$root_dir/dist/${app_name}.app"

resolve_surteam_identity() {
  if [[ -n "${CODESIGN_IDENTITY:-}" ]]; then
    printf '%s\n' "$CODESIGN_IDENTITY"
    return 0
  fi
  local found
  found="$(security find-identity -p codesigning 2>/dev/null | awk '/"SurTeamCode"/ { print $2; exit }')"
  if [[ -z "$found" ]]; then
    echo "error: SurTeamCode signing identity not found in keychain; import SurTeamCode.p12 or set CODESIGN_IDENTITY" >&2
    exit 1
  fi
  printf '%s\n' "$found"
}

if [[ "$skip_build" == "0" ]]; then
  codesign_identity="$(resolve_surteam_identity)"
  if [[ "$codesign_identity" == "-" ]]; then
    echo "error: ad-hoc signing is not allowed for local upgrades; use the SurTeamCode certificate" >&2
    exit 1
  fi
  echo "Building $app_name ($variant) with SurTeam signature..."
  WATER_APP_VARIANT="$variant" \
    CODESIGN_IDENTITY="$codesign_identity" \
    CODESIGN_REQUIRED=1 \
    bash "$root_dir/scripts/build-go-macos-app.sh"
fi

if [[ ! -d "$built_app" ]]; then
  echo "error: built app bundle not found at $built_app" >&2
  exit 1
fi

codesign --verify --deep --strict "$built_app"
sig_info="$(codesign -dv "$built_app" 2>&1)"
if grep -Fq "Signature=adhoc" <<<"$sig_info"; then
  echo "error: refusing to install ad-hoc signed bundle $built_app (TCC permissions would break across upgrades)" >&2
  exit 1
fi

if [[ ! -w "$install_dir" ]]; then
  echo "error: install directory $install_dir is not writable" >&2
  exit 1
fi

staging_app="${install_dir}/.${app_name}.app.staging.$$"
backup_app="${install_dir}/.${app_name}.app.backup.$$"
cleanup() {
  rm -rf "$staging_app"
}
trap cleanup EXIT

rm -rf "$staging_app" "$backup_app"
ditto "$built_app" "$staging_app"
codesign --verify --deep --strict "$staging_app"

target_exec="${target_app}/Contents/MacOS/${gui_binary}"

# Use the original executable path and individual argv entries. The merged binary
# also hosts server, PTY, CLI, MCP and updater roles; never signal by process name.
if [[ "$relaunch" == "1" ]]; then
  python_bin="${WATER_PYTHON:-${HOME}/.venv/bin/python}"
  if [[ ! -x "$python_bin" ]]; then python_bin="$(command -v python3)"; fi
fi

list_gui_pids() {
  "$python_bin" "$root_dir/scripts/local-macos-gui-pids.py" "$target_exec"
}

wait_for_gui_exit() {
  local attempts="$1" remaining_pids i
  for ((i=0; i<attempts; i++)); do
    remaining_pids="$(list_gui_pids)" || return 2
    [[ -z "$remaining_pids" ]] && return 0
    sleep 0.1
  done
  return 1
}

stop_gui() {
  local remaining_pids
  remaining_pids="$(list_gui_pids)" || return 1
  [[ -z "$remaining_pids" ]] && return 0
  echo "Requesting running $app_name GUI to quit (preserving water-server and terminals)..."
  # Address existing GUI PIDs, not an app name/path which may launch it or
  # select a different copy via LaunchServices.
  osascript -l JavaScript -e 'ObjC.import("AppKit");
    function run(pids) {
      pids.forEach(function(pid) {
        var app = $.NSRunningApplication.runningApplicationWithProcessIdentifier(Number(pid));
        if (app && !app.isNil()) app.terminate;
      });
    }' $remaining_pids >/dev/null 2>&1 || true
  if wait_for_gui_exit 25; then return 0; fi
  remaining_pids="$(list_gui_pids)" || return 1
  if [[ -n "$remaining_pids" ]]; then
    echo "$remaining_pids" | xargs kill -TERM >/dev/null 2>&1 || true
    if wait_for_gui_exit 20; then return 0; fi
  fi
  remaining_pids="$(list_gui_pids)" || return 1
  if [[ -n "$remaining_pids" ]]; then
    echo "Force-stopping unresponsive $app_name GUI (preserving water-server and terminals)..."
    echo "$remaining_pids" | xargs kill -KILL >/dev/null 2>&1 || true
    if wait_for_gui_exit 10; then return 0; fi
  fi
  remaining_pids="$(list_gui_pids)" || return 1
  [[ -z "$remaining_pids" ]]
}

# Stage and verify first, but quit the running GUI before renaming or deleting
# the bundle it was launched from. Never replace or launch if exit was not
# verified; a failed discovery is not evidence that no GUI is running.
if [[ "$relaunch" == "1" ]]; then
  if ! stop_gui; then
    echo "error: could not verify that all running $app_name GUI processes exited; installation aborted" >&2
    exit 1
  fi
fi

if [[ -d "$target_app" ]]; then
  mv "$target_app" "$backup_app"
fi
if ! mv "$staging_app" "$target_app"; then
  if [[ -d "$backup_app" ]]; then
    mv "$backup_app" "$target_app" || true
  fi
  echo "error: failed to move staged app into $target_app" >&2
  exit 1
fi
rm -rf "$backup_app"

echo "Installed $target_app"
codesign -dv "$target_app" 2>&1 | grep -E '^(Executable|Identifier|Authority|Signature)=' || true

if [[ "$relaunch" == "1" ]]; then
  remaining_pids="$(list_gui_pids)"
  if [[ -n "$remaining_pids" ]]; then
    echo "error: $app_name GUI started during installation; refusing to launch a second GUI" >&2
    exit 1
  fi
  open -a "$target_app"
  echo "Relaunched $target_app"
else
  echo "Next: quit and reopen $app_name (Cmd+Q / Quit GUI, NOT 'Quit GUI and Local Server') to load the new version while keeping existing terminals."
fi
