#!/bin/bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd -P)"
cd "$root"
mkdir -p dist
stage="$(mktemp -d "$root/dist/.build.XXXXXXXX")"
trap 'rm -rf "$stage"' EXIT
app="$stage/Amoo Desk 2.app"
res="$app/Contents/Resources"
mkdir -p "$res" "$app/Contents/MacOS" "$stage/AppIcon.iconset"
cp mac/Info.plist "$app/Contents/"
cp -R licenses "$res/"
plutil -lint "$app/Contents/Info.plist"
export MACOSX_DEPLOYMENT_TARGET=13.0
for arch in arm64 x86_64; do
    goarch="$arch"
    if [ "$arch" = x86_64 ]; then goarch=amd64; fi
    GOOS=darwin GOARCH="$goarch" CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$stage/desk-$arch" .
    xcrun swiftc -O -parse-as-library -swift-version 5 -target "$arch-apple-macosx13.0" mac/main.swift -o "$stage/app-$arch"
done
xcrun lipo -create "$stage/desk-arm64" "$stage/desk-x86_64" -output "$res/amoodesk"
xcrun lipo -create "$stage/app-arm64" "$stage/app-x86_64" -output "$app/Contents/MacOS/AmooDesk2"
xcrun swiftc -O mac/icon.swift -o "$stage/draw-icon"
"$stage/draw-icon" "$stage/master.png"
for size in 16 32 128 256 512; do
    for scale in 1 2; do
        pixels=$((size * scale))
        name="icon_${size}x${size}"
        if [ "$scale" = 2 ]; then name="${name}@2x"; fi
        /usr/bin/sips -z "$pixels" "$pixels" "$stage/master.png" --out "$stage/AppIcon.iconset/$name.png" >/dev/null
    done
done
/usr/bin/iconutil -c icns "$stage/AppIcon.iconset" -o "$res/AppIcon.icns"
codesign --force --sign - "$res/amoodesk"
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"
target="$root/dist/Amoo Desk 2.app"
if [ -e "$target" ]; then mv "$target" "$stage/previous.app"; fi
mv "$app" "$target"
printf '%s\n' "$target"
