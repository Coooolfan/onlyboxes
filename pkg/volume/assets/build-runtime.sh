#!/usr/bin/env bash
# Rebuild the native storage tools embedded in Linux Workers.
set -euo pipefail
cd "$(dirname "$0")"
arch=${1:?specify amd64 or arm64}
case "$arch" in amd64|arm64) ;; *) exit 2;; esac
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
docker buildx build --platform "linux/$arch" --output "type=local,dest=$out" - < Dockerfile
install -m 644 "$out/runtime.tar.gz" "linux_$arch.tar.gz"
