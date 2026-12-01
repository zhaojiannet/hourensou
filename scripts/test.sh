#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

# 测试要跑 git（判断提交推送没有），alpine 版不带 git，用同版本的 Debian 版
GO_IMAGE=golang:1.27.4
./scripts/build-css.sh internal/web/assets/input.css internal/web/assets/style.css
docker run --rm -v "$PWD":/src -w /src \
  -v hourensou-gomod:/go/pkg/mod -v hourensou-gocache:/root/.cache/go-build \
  -e CGO_ENABLED=0 "$GO_IMAGE" sh -c 'go vet ./... && go test ./... "$@"' sh "$@"
