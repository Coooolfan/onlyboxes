#!/usr/bin/env bash
# Rebuild the native tools embedded in Linux worker binaries.
set -euo pipefail
cd "$(dirname "$0")"
arch=${1:?specify amd64 or arm64}
case "$arch" in amd64|arm64) ;; *) exit 2;; esac
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
docker buildx build --platform "linux/$arch" -f build.Dockerfile --output "type=local,dest=$out" .
install -m 644 "$out/runtime.tar.gz" "../internal/volume/assets/linux_$arch.tar.gz"
