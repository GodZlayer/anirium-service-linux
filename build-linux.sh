#!/usr/bin/env bash
# Builds the Linux-only service binaries (amd64 and arm64).
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p dist
for arch in amd64 arm64; do
	echo "building linux/$arch"
	CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
		go build -buildvcs=false -trimpath -ldflags="-s -w" \
		-o "dist/anirium-service-linux-$arch" .
done
chmod +x dist/anirium-service-linux-*
echo "done: dist/"