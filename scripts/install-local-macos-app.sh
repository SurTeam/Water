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
      sed -n '4,16p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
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
    pty_binary="water-pty"
    ;;
  dev)
    app_name="Water Dev"
    bundle_id="dev.water.terminal.dev"
    gui_binary="water-dev"
    pty_binary="water-pty-dev"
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
    WATER_LOCAL_PREVIOUS_APP="$target_app" \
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
# If local builds produced byte-identical signed PTY helpers, retain the
# installed inode across the bundle swap. This also preserves its mtime so
# the running supervisor is not falsely considered a new generation.
old_pty="$target_app/Contents/MacOS/$pty_binary"
new_pty="$staging_app/Contents/MacOS/$pty_binary"
if [[ -f "$old_pty" && ! -L "$old_pty" && -f "$new_pty" && ! -L "$new_pty" ]] &&
    cmp -s "$old_pty" "$new_pty"; then
  if ! ln "$old_pty" "$new_pty.reuse"; then
    echo "error: unable to preserve unchanged PTY helper inode; installation aborted" >&2
    exit 1
  fi
  mv -f "$new_pty.reuse" "$new_pty"
  echo "Preserved unchanged PTY helper executable"
fi
codesign --verify --deep --strict "$staging_app"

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

target_exec="${target_app}/Contents/MacOS/${gui_binary}"

list_gui_pids() {
  local pid cmd args first_arg
  while read -r pid cmd; do
    [[ -z "$pid" || -z "$cmd" ]] && continue
    if [[ "$cmd" != "$target_exec" && "$cmd" != "$target_exec "* ]]; then
      continue
    fi
    args="${cmd#"$target_exec"}"
    read -r first_arg _ <<<"$args" || first_arg=""
    case "$first_arg" in
      ""|-psn_*|--foreground|--control-socket|--control-socket=*|--socket|--socket=*|--config|--config=*|--ssh|--ssh=*)
        echo "$pid"
        ;;
    esac
  done < <(ps -axo pid=,command= 2>/dev/null || true)
}

if [[ "$relaunch" == "1" ]]; then
  if [[ -n "$(list_gui_pids || true)" ]]; then
    echo "Requesting running $app_name GUI to quit (preserving water-server and terminals)..."
    osascript -e 'with timeout of 2 seconds' -e "tell application \"$app_name\" to quit" -e 'end timeout' >/dev/null 2>&1 || true
    for _ in $(seq 1 25); do
      if [[ -z "$(list_gui_pids || true)" ]]; then
        break
      fi
      sleep 0.1
    done
    remaining_pids="$(list_gui_pids || true)"
    if [[ -n "$remaining_pids" ]]; then
      echo "$remaining_pids" | xargs kill -TERM >/dev/null 2>&1 || true
      for _ in $(seq 1 20); do
        if [[ -z "$(list_gui_pids || true)" ]]; then
          break
        fi
        sleep 0.1
      done
    fi
    remaining_pids="$(list_gui_pids || true)"
    if [[ -n "$remaining_pids" ]]; then
      echo "Force-stopping unresponsive $app_name GUI (preserving water-server and terminals)..."
      echo "$remaining_pids" | xargs kill -KILL >/dev/null 2>&1 || true
      for _ in $(seq 1 10); do
        if [[ -z "$(list_gui_pids || true)" ]]; then
          break
        fi
        sleep 0.1
      done
    fi
  fi
  open -a "$target_app"
  echo "Relaunched $target_app"
else
  echo "Next: quit and reopen $app_name (Cmd+Q / Quit GUI, NOT 'Quit GUI and Local Server') to load the new version while keeping existing terminals."
fi
