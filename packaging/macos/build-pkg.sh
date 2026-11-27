#!/usr/bin/env bash
set -euo pipefail

version="$1"
output="$2"
mkdir -p "$output"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/root/usr/local/bin"
app="$work/root/Applications/Codex Retry Proxy.app/Contents"
mkdir -p "$app/MacOS" "$app/Resources" "$work/icon.iconset"
cp packaging/macos/Info.plist "$app/Info.plist"
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $version" -c "Set :CFBundleVersion $version" "$app/Info.plist"
install -m 755 packaging/macos/launch "$app/MacOS/launch"
install -m 755 packaging/macos/start.command "$app/Resources/start.command"
for size in 16 32 128 256 512; do
    sips -z "$size" "$size" assets/icon.png --out "$work/icon.iconset/icon_${size}x${size}.png" >/dev/null
    sips -z "$((size * 2))" "$((size * 2))" assets/icon.png --out "$work/icon.iconset/icon_${size}x${size}@2x.png" >/dev/null
done
iconutil -c icns "$work/icon.iconset" -o "$app/Resources/icon.icns"
export CGO_ENABLED=0 GOOS=darwin

for arch in amd64 arm64; do
    export GOARCH="$arch"
    name="codex-retry-proxy-darwin-$arch"
    binary="$work/root/usr/local/bin/codex-retry-proxy"

    go build -trimpath -o "$binary" .
    zip -q -j "$output/$name.zip" "$binary"
    tar -czf "$output/$name.tar.gz" -C "$work/root/usr/local/bin" codex-retry-proxy

    go build -trimpath -ldflags '-X main.installMode=installed' -o "$binary" .
    pkgbuild --root "$work/root" --identifier io.github.dinosaureggs.codex-retry-proxy --version "$version" --install-location / "$output/$name.pkg"
done
