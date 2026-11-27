#!/usr/bin/env bash
set -euo pipefail

version="$1"
output="$2"
mkdir -p "$output"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export CGO_ENABLED=0 GOOS=linux

for arch in amd64 arm64; do
    export GOARCH="$arch"
    name="codex-retry-proxy-linux-$arch"
    binary="$work/codex-retry-proxy"

    go build -trimpath -o "$binary" .
    zip -q -j "$output/$name.zip" "$binary"
    tar -czf "$output/$name.tar.gz" -C "$work" codex-retry-proxy

    go build -trimpath -ldflags '-X main.installMode=installed' -o "$binary" .
    export PACKAGE_VERSION="$version" PACKAGE_ARCH="$arch" PACKAGE_BINARY="$binary"
    nfpm package --config packaging/linux/nfpm.yaml --packager deb --target "$output/$name.deb"
    nfpm package --config packaging/linux/nfpm.yaml --packager rpm --target "$output/$name.rpm"
done
