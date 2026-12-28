#!/bin/bash
# No UI launch unless explicitly requested on a disposable CI account.
set -euo pipefail
cd "$(dirname "$0")/../dist"
if [[ $# -gt 1 || ( $# -eq 1 && $1 != --desktop ) ]]; then
  echo 'usage: bash pc-macos/Tests/verify-preview.sh [--desktop]' >&2
  exit 2
fi
if [[ -n $(git status --porcelain --untracked-files=normal -- .. ../../pc-windows) ]]; then
  echo 'Preview verification needs a clean, committed build.' >&2
  exit 1
fi
PLIST_VERSION=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' ../Info.plist)
PLIST_BUILD=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleVersion' ../Info.plist)
if [[ -n ${AIRCLIP_RELEASE_VERSION:-} ]]; then
  export PREVIEW_VERSION="${AIRCLIP_RELEASE_VERSION#v}"
else
  export PREVIEW_VERSION="$PLIST_VERSION-preview.$(git rev-parse --short=12 HEAD)"
fi
PREVIEW="AirClip-macOS-arm64-v$PREVIEW_VERSION"
# Bind the manifest to this checkout, not to a leftover DMG in the same directory.
test "$(shasum -a 256 "$PREVIEW.dmg")" = "$(cat SHA256SUMS)"
hdiutil verify "$PREVIEW.dmg"
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/airclip-check.XXXXXXXX")
export RUNNER_TEMP="$work"
mount="$work/volume"
mkdir "$mount"
trap 'rmdir "$mount" "$work" 2>/dev/null || true' EXIT
hdiutil attach -readonly -nobrowse -mountpoint "$mount" "$PREVIEW.dmg"
trap 'hdiutil detach "$mount" && rm -rf "$work"' EXIT
app="$mount/AirClip.app"
helper="$app/Contents/Helpers/airclip-core"
test "$(readlink "$mount/Applications")" = /Applications
test -s "$app/Contents/Resources/AirClip.icns"
plutil -lint "$app/Contents/Info.plist"
test "$(plutil -extract CFBundleShortVersionString raw "$app/Contents/Info.plist")" = "$PLIST_VERSION"
test "$(plutil -extract CFBundleVersion raw "$app/Contents/Info.plist")" = "$PLIST_BUILD"
if [[ "$PREVIEW_VERSION" == "$PLIST_VERSION" ]]; then
  ! plutil -extract AirClipPreviewVersion raw "$app/Contents/Info.plist" >/dev/null 2>&1
else
  test "$(plutil -extract AirClipPreviewVersion raw "$app/Contents/Info.plist")" = "$PREVIEW_VERSION"
fi
test "$(plutil -extract LSMinimumSystemVersion raw "$app/Contents/Info.plist")" = 13.0
for binary in "$app/Contents/MacOS/AirClip" "$helper"; do
  test -x "$binary"
  test "$(lipo -archs "$binary")" = arm64
done
codesign --verify --strict --verbose=2 "$helper"
codesign --verify --deep --strict --verbose=2 "$app"
# The DMG is always ARM64. When hosted ARM runners are busy, exercise
# the identical sources on an Intel Mac using a disposable local build.
if [[ $(uname -m) == x86_64 ]]; then
  native="$RUNNER_TEMP/Native.app"
  cp -R "$app" "$native"
  app="$native"
  helper="$app/Contents/Helpers/airclip-core"
  (cd ../../pc-windows && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$PREVIEW_VERSION" -o "$helper" ./cmd/airclip-mac)
  xcrun swiftc -O -parse-as-library -swift-version 5 -target x86_64-apple-macosx13.0 ../Sources/*.swift -o "$app/Contents/MacOS/AirClip"
  codesign --force --sign - --timestamp=none "$helper"
  codesign --force --sign - --timestamp=none "$app"
fi
python3 ../Tests/preview-state.py "$helper" "$PREVIEW_VERSION"
if [[ ${1:-} == --desktop ]]; then
  bash ../Tests/desktop.sh "$app"
fi
