#!/bin/bash
# Run with bash pc-macos/build.sh on Apple Silicon with Xcode tools and Go.
set -euo pipefail

cd "$(dirname "$0")"
mac_dir="$PWD"
out="$mac_dir/dist"
mkdir -p "$out"
work=$(mktemp -d "$out/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT

app="$work/stage/AirClip.app"
contents="$app/Contents"
helper="$contents/Helpers/airclip-core"
executable="$contents/MacOS/AirClip"
mkdir -p "$contents"/{Helpers,MacOS,Resources}
web="$contents/Resources/Web"
mkdir -p "$web"
python3 bundle_web.py "$web/mac.html"
cp Info.plist "$contents/Info.plist"
plutil -lint "$contents/Info.plist"
base_version=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' Info.plist)
if [[ -n ${AIRCLIP_RELEASE_VERSION:-} ]]; then
  version="${AIRCLIP_RELEASE_VERSION#v}"
  if [[ "$version" != "$base_version" && "$version" != "$base_version"-* ]]; then
    echo "AIRCLIP_RELEASE_VERSION ($version) does not match Info.plist CFBundleShortVersionString ($base_version)" >&2
    exit 1
  fi
  if [[ "$version" != "$base_version" ]]; then
    plutil -insert AirClipPreviewVersion -string "$version" "$contents/Info.plist"
  fi
else
  revision=$(git rev-parse --short=12 HEAD)
  if [[ -n $(git status --porcelain --untracked-files=normal -- ../pc-macos ../pc-windows) ]]; then
    revision="$revision-dirty"
  fi
  version="$base_version-preview.$revision"
  plutil -insert AirClipPreviewVersion -string "$version" "$contents/Info.plist"
fi
dmg="AirClip-macOS-arm64-v$version.dmg"

export MACOSX_DEPLOYMENT_TARGET=13.0
(
  cd ../pc-windows
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w -X main.version=$version" \
    -o "$helper" ./cmd/airclip-mac
)
xcrun swiftc -parse-as-library -swift-version 5 -target arm64-apple-macosx13.0 -O \
  -framework AppKit -framework WebKit -framework ServiceManagement -framework Carbon Sources/*.swift -o "$executable"

icons="$work/AirClip.iconset"
mkdir "$icons"
for size in 16 32 128 256 512; do
  for scale in 1 2; do
    px=$((size * scale))
    suffix=''
    if [[ $scale == 2 ]]; then suffix='@2x'; fi
    sips -z "$px" "$px" ../pc-windows/assets/airclip-256.png \
      --out "$icons/icon_${size}x${size}${suffix}.png" >/dev/null
  done
done
iconutil -c icns "$icons" -o "$contents/Resources/AirClip.icns"

# Sign nested code first. This preview has no Developer ID or notarization.
codesign --force --sign - --timestamp=none "$helper"
codesign --force --sign - --timestamp=none "$app"
codesign --verify --deep --strict --verbose=2 "$app"
ln -s /Applications "$work/stage/Applications"
hdiutil create -volname AirClip -srcfolder "$work/stage" -format UDZO "$work/$dmg"
(
  cd "$work"
  shasum -a 256 "$dmg" > SHA256SUMS
  mv "$dmg" SHA256SUMS "$out/"
)
printf 'Built %s/%s\n' "$out" "$dmg"
