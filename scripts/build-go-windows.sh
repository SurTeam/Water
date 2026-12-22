#!/usr/bin/env bash
set -euo pipefail

# Cross-build Windows GUI packages on macOS or Linux; no Windows host required.
# Usage: WATER_APP_VARIANT=release bash scripts/build-go-windows.sh [all|amd64|arm64]
# PYTHON selects the Python 3 interpreter. Product version defaults to VERSION.
# WINDOWS_SIGN_REQUIRED=1 requires Authenticode credentials below. Unsigned is the dev default.
# WINDOWS_SIGN_P12, WINDOWS_SIGN_PASSWORD_FILE, WINDOWS_SIGN_CA_FILE enable signing.
# WINDOWS_SIGN_TIMESTAMP_URL optionally selects an RFC3161 timestamp service.
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"
variant="${WATER_APP_VARIANT:-dev}"
version="${WATER_APP_VERSION:-$(cat VERSION)}"
selection="${1:-all}"
python="${PYTHON:-python3}"
case "$variant" in
  dev)
    suffix=-dev
    app_name="Water Dev"
    installer_prefix="Water-Dev"
    uninstall_key="Water-Dev"
    ;;
  release)
    suffix=
    app_name="Water"
    installer_prefix="Water"
    uninstall_key="Water"
    ;;
  *) echo 'error: WATER_APP_VARIANT must be dev or release' >&2; exit 1 ;;
esac
case "$selection" in
  all) architectures=(amd64 arm64) ;;
  amd64|arm64) architectures=("$selection") ;;
  *) echo 'usage: build-go-windows.sh [all|amd64|arm64]' >&2; exit 1 ;;
esac
[[ $# -le 1 && -n "$version" ]] || { echo 'error: invalid arguments or empty version' >&2; exit 1; }
sign_p12="${WINDOWS_SIGN_P12:-}"
if [[ -n "$sign_p12" ]]; then
  command -v osslsigncode >/dev/null
  [[ -f "$sign_p12" && -f "${WINDOWS_SIGN_PASSWORD_FILE:-}" && -f "${WINDOWS_SIGN_CA_FILE:-}" ]] || {
    echo 'error: signing requires P12, password file and verification CA file' >&2; exit 1;
  }
elif [[ "${WINDOWS_SIGN_REQUIRED:-0}" != 0 || -n "${WINDOWS_SIGN_PASSWORD_FILE:-}${WINDOWS_SIGN_CA_FILE:-}" ]]; then
  echo 'error: WINDOWS_SIGN_P12 is required for signing' >&2; exit 1
fi
export WATER_APP_VARIANT="$variant" WATER_APP_VERSION="$version"
"$python" scripts/build-go-embedded-servers.py
revision="$("$python" -c 'import json; print(json.load(open("internal/goremote/payloads/manifest.json"))["identity"]["server_revision"])')"
identity_pkg=github.com/SurTeam/Water/internal/gobuild
flags="-X $identity_pkg.Variant=$variant -X $identity_pkg.Version=$version -X $identity_pkg.ServerRevision=$revision"
if [[ "$variant" == release ]]; then flags="-s -w $flags"; fi
mkdir -p dist
sign_executable() {
  local target="$1"
  if [[ -n "$sign_p12" ]]; then
    local sign_args=(-pkcs12 "$sign_p12" -readpass "$WINDOWS_SIGN_PASSWORD_FILE" -h sha256 -n Water)
    if [[ -n "${WINDOWS_SIGN_TIMESTAMP_URL:-}" ]]; then sign_args+=(-ts "$WINDOWS_SIGN_TIMESTAMP_URL"); fi
    osslsigncode sign "${sign_args[@]}" -in "$target" -out "$target.signed"
    osslsigncode verify -CAfile "$WINDOWS_SIGN_CA_FILE" -in "$target.signed"
    mv "$target.signed" "$target"
  fi
}

icon_file="$root_dir/target/go-windows/$variant/water.ico"
mkdir -p "$(dirname "$icon_file")"
"$python" - "$root_dir/assets/macos/Water.png" "$icon_file" <<'PY' || rm -f "$icon_file"
from pathlib import Path
import sys
src, dst = Path(sys.argv[1]), Path(sys.argv[2])
if not src.is_file():
    raise SystemExit(1)
from PIL import Image
with Image.open(src) as img:
    img.convert("RGBA").save(dst, format="ICO", sizes=[(16, 16), (32, 32), (48, 48), (64, 64), (128, 128), (256, 256)])
PY

for architecture in "${architectures[@]}"; do
  stage="$root_dir/target/go-windows/$variant/$architecture/package"
  rm -rf "$stage"
  mkdir -p "$stage"
  exe_name="water$suffix.exe"
  GOOS=windows GOARCH="$architecture" CGO_ENABLED=0 go build -trimpath -ldflags="$flags" -o "$stage/$exe_name" ./cmd/water
  sign_executable "$stage/$exe_name"
  cp internal/goremote/payloads/manifest.json "$stage/payload-manifest.json"
  PYTHON="$python" bash scripts/package-licenses.sh "$stage/Licenses"
  install -d -m 755 "$stage/skills/water-control"
  install -m 644 "$root_dir/.agents/skills/water-control/SKILL.md" "$stage/skills/water-control/SKILL.md"

  standalone="$root_dir/dist/water$suffix-$version-windows-$architecture.exe"
  cp "$stage/$exe_name" "$standalone"
  echo "Built $standalone"

  archive="$root_dir/dist/water$suffix-$version-windows-$architecture.zip"
  "$python" - "$stage" "$archive" <<'PY'
import hashlib
from pathlib import Path
import sys
import zipfile
stage, archive = map(Path, sys.argv[1:])
with zipfile.ZipFile(archive, 'w', compression=zipfile.ZIP_DEFLATED, compresslevel=6) as bundle:
    for path in sorted(stage.rglob('*')):
        if path.is_symlink():
            raise SystemExit('unexpected package symlink: ' + str(path))
        if path.is_file():
            bundle.write(path, path.relative_to(stage).as_posix())
with zipfile.ZipFile(archive) as bundle:
    if bundle.testzip() is not None:
        raise SystemExit('ZIP integrity check failed')
print('Built', archive)
print('SHA256', hashlib.sha256(archive.read_bytes()).hexdigest())
PY

  if command -v makensis >/dev/null 2>&1; then
    installer="$root_dir/dist/$installer_prefix-$version-windows-$architecture-setup.exe"
    nsis_args=(
      -V2
      "-DAPP_NAME=$app_name"
      "-DAPP_DIR_NAME=$app_name"
      "-DEXE_NAME=$exe_name"
      "-DAPP_VERSION=$version"
      "-DAPP_ARCH=$architecture"
      "-DUNINSTALL_KEY=$uninstall_key"
      "-DSTAGE_DIR=$stage"
      "-DOUT_FILE=$installer"
    )
    if [[ -f "$icon_file" ]]; then
      nsis_args+=("-DICON_FILE=$icon_file")
    fi
    makensis "${nsis_args[@]}" "$root_dir/scripts/windows/water.nsi"
    sign_executable "$installer"
    echo "Built $installer"
  elif [[ "${WINDOWS_NSIS_REQUIRED:-0}" != 0 ]]; then
    echo "error: makensis is required for Windows installer packaging" >&2
    exit 1
  fi
done
