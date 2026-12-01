#!/bin/sh
# Build z2m-donoff for the boards (arm64) and this machine; the version is the git describe.
set -e
cd "$(dirname "$0")"
V=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
go vet ./...
go test ./...
for a in arm64 amd64; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$a go build -trimpath -ldflags "-s -w -X main.version=$V" -o dist/z2m-donoff-linux-$a ./cmd/z2m-donoff
done
ls -l dist/
