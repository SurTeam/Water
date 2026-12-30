#!/usr/bin/env bash
set -euo pipefail

# Native macOS Water.app build for the Go rewrite.
#
# Environment:
#   WATER_APP_VARIANT   dev (default) or release
#   WATER_APP_VERSION   product version (default: VERSION)
#   CODESIGN_IDENTITY   codesign identity (default: - for ad-hoc)
#   CODESIGN_REQUIRED   require a non-ad-hoc identity (default: 0)
#   CODESIGN_SKIP       leave the bundle unsigned (default: 0)
#   WATER_LOCAL_PREVIOUS_APP   existing app path for stable local PTY helper builds

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: the Ebitengine macOS app must be built natively on macOS" >&2
  exit 1
fi

archive_arch="${GOARCH:-$(go env GOHOSTARCH)}"
case "$archive_arch" in
  arm64) clang_arch=arm64 ;;
  amd64) clang_arch=x86_64 ;;
  *) echo 'error: unsupported macOS target architecture' >&2; exit 1 ;;
esac
export GOOS=darwin GOARCH="$archive_arch" CGO_ENABLED=1
export CC="${CC:-clang -arch $clang_arch}" CXX="${CXX:-clang++ -arch $clang_arch}"

variant="${WATER_APP_VARIANT:-dev}"
case "$variant" in
  dev)
    app_name="Water Dev"
    bundle_id="dev.water.terminal.dev"
    gui_installed_name="water-dev"
    pty_installed_name="water-pty-dev"
    ;;
  release)
    app_name="Water"
    bundle_id="dev.water.terminal"
    gui_installed_name="water"
    pty_installed_name="water-pty"
    ;;
  *)
    echo "error: WATER_APP_VARIANT must be dev or release" >&2
    exit 1
    ;;
esac

version="${WATER_APP_VERSION:-$(cat "$root_dir/VERSION")}"
[[ -n "$version" ]] || { echo "error: product version is empty" >&2; exit 1; }

identity_pkg="github.com/SurTeam/Water/internal/gobuild"
server_revision="$(bash "$root_dir/scripts/server-revision.sh")"
ldflags="-X ${identity_pkg}.Variant=${variant} -X ${identity_pkg}.Version=${version} -X ${identity_pkg}.ServerRevision=${server_revision}"
if [[ "$variant" == "release" ]]; then
  ldflags="-s -w ${ldflags}"
fi

build_dir="$root_dir/target/go-app/$variant/$archive_arch"
app_dir="$root_dir/dist/${app_name}.app"
contents_dir="$app_dir/Contents"
macos_dir="$contents_dir/MacOS"
resources_dir="$contents_dir/Resources"

mkdir -p "$build_dir"
WATER_APP_VARIANT="$variant" WATER_APP_VERSION="$version"   bash "$root_dir/scripts/build-go-embedded-servers.sh"

go build -trimpath -ldflags="$ldflags" -o "$build_dir/water" ./cmd/water

rm -rf "$app_dir"
mkdir -p "$macos_dir" "$resources_dir"
install -m 755 "$build_dir/water" "$macos_dir/$gui_installed_name"
# A local GUI-only rebuild must not replace the executable that owns live PTYs.
# Build a headless helper independent of GUI/product/VCS metadata. A real
# backend-code/toolchain change still generates new code, deliberately.
if [[ -n "${WATER_LOCAL_PREVIOUS_APP:-}" ]]; then
  CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$build_dir/pty-helper" ./cmd/water-pty
  install -m 755 "$build_dir/pty-helper" "$macos_dir/$pty_installed_name"
fi
install -m 644 "$root_dir/assets/macos/Water.icns" "$resources_dir/Water.icns"
bash "$root_dir/scripts/package-licenses.sh" "$resources_dir/Licenses"

install -d -m 755 "$resources_dir/skills/water-control"
install -m 644 "$root_dir/.agents/skills/water-control/SKILL.md"   "$resources_dir/skills/water-control/SKILL.md"

template="$root_dir/assets/macos/Info.plist.template"
if [[ ! -f "$template" ]]; then
  echo "error: missing $template" >&2
  exit 1
fi
entitlements="$root_dir/assets/macos/entitlements.plist"
if [[ ! -f "$entitlements" ]]; then
  echo "error: missing $entitlements" >&2
  exit 1
fi
plutil -lint "$entitlements" >/dev/null
sed -e "s/__WATER_VERSION__/$version/g"     -e "s/__BUNDLE_ID__/$bundle_id/g"     -e "s/__APP_NAME__/$app_name/g"     -e "s/__EXECUTABLE__/$gui_installed_name/g"     "$template" > "$contents_dir/Info.plist"

plutil -lint "$contents_dir/Info.plist" >/dev/null

codesign_identity="${CODESIGN_IDENTITY:--}"
codesign_required="${CODESIGN_REQUIRED:-0}"
codesign_skip="${CODESIGN_SKIP:-0}"
if [[ "$codesign_skip" != "0" && "$codesign_skip" != "1" ]]; then
  echo "error: CODESIGN_SKIP must be 0 or 1" >&2
  exit 1
fi
if [[ "$codesign_skip" == "1" ]]; then
  [[ "$codesign_required" == "0" ]] || {
    echo "error: CODESIGN_REQUIRED cannot be used with CODESIGN_SKIP=1" >&2
    exit 1
  }
elif [[ "$codesign_required" != "0" && "$codesign_identity" == "-" ]]; then
  echo "error: CODESIGN_REQUIRED is set but CODESIGN_IDENTITY is ad-hoc" >&2
  exit 1
elif [[ "$codesign_identity" == "-" ]]; then
  # Detached server/PTY processes launched from the merged binary disclaim
  # LaunchServices ownership, so the binary must carry the app bundle
  # identifier and TCC entitlements to match System Settings.
  if [[ -x "$macos_dir/$pty_installed_name" ]]; then
    codesign --force --sign - --identifier "$bundle_id" --entitlements "$entitlements" "$macos_dir/$pty_installed_name" >/dev/null
  fi
  codesign --force --sign - --identifier "$bundle_id" --entitlements "$entitlements" "$macos_dir/$gui_installed_name" >/dev/null
  codesign --force --sign - --entitlements "$entitlements" "$app_dir" >/dev/null
else
  if [[ -x "$macos_dir/$pty_installed_name" ]]; then
    pty_helper="$macos_dir/$pty_installed_name"
    codesign --force --options runtime --timestamp --identifier "$bundle_id" --entitlements "$entitlements" --sign "$codesign_identity" "$pty_helper" >/dev/null
    # Signing timestamps can differ even for identical code. Compare the code
    # directory identity and signing chain, and reuse only a valid helper with
    # identical code and signer, preserving its original bytes and mtime.
    previous_helper="$WATER_LOCAL_PREVIOUS_APP/Contents/MacOS/$pty_installed_name"
    if [[ -f "$previous_helper" && ! -L "$previous_helper" ]] &&
        codesign --verify --strict "$previous_helper" >/dev/null 2>&1; then
      previous_identity="$(codesign -dv --verbose=4 "$previous_helper" 2>&1 | grep -E '^(CDHash|Identifier|TeamIdentifier|Authority)=')"
      current_identity="$(codesign -dv --verbose=4 "$pty_helper" 2>&1 | grep -E '^(CDHash|Identifier|TeamIdentifier|Authority)=')"
      if [[ "$previous_identity" == "$current_identity" && "$current_identity" == *"CDHash="* ]]; then
        cp -p "$previous_helper" "$pty_helper"
        echo "Reused unchanged signed PTY helper"
      fi
    fi
  fi
  codesign --force --options runtime --timestamp --identifier "$bundle_id" --entitlements "$entitlements" --sign "$codesign_identity" "$macos_dir/$gui_installed_name" >/dev/null
  codesign --force --options runtime --timestamp --entitlements "$entitlements" --sign "$codesign_identity" "$app_dir" >/dev/null
fi

if [[ "$codesign_skip" != "1" ]]; then
  codesign --verify --deep --strict "$app_dir"
fi

zip_name="${app_name}-${version}-macOS-${archive_arch}.zip"
zip_path="$root_dir/dist/$zip_name"
rm -f "$zip_path"
ditto -c -k --sequesterRsrc --keepParent "$app_dir" "$zip_path"
test -s "$zip_path"

echo "Built $app_dir"
echo "Built $zip_path"
