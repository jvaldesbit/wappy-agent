#!/usr/bin/env bash
# Compila los binarios de todas las plataformas en dist/ con su SHA256SUMS.
set -euo pipefail
cd "$(dirname "$0")"
V="${1:-$(git describe --tags --always 2>/dev/null || echo dev)}"
rm -rf dist && mkdir -p dist
for t in linux/amd64 linux/arm64 windows/amd64 darwin/arm64; do
  os=${t%/*}; arch=${t#*/}; ext=""; [ "$os" = windows ] && ext=".exe"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$V" -o "dist/wappy-$os-$arch$ext" .
  echo "✓ dist/wappy-$os-$arch$ext"
done
(cd dist && sha256sum wappy-* > SHA256SUMS)
