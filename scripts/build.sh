#!/usr/bin/env sh
set -eu
cd "$(dirname "$0")/.."
npm ci --prefix web --no-audit --no-fund
npm run build --prefix web
mkdir -p dist
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dist/ts-aio ./cmd/ts-aio
