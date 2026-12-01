#!/bin/sh
# 在容器里生成页面 CSS、编译 macOS arm64 的 bin/hourensou。本机不装 Go
set -eu
cd "$(dirname "$0")/.."

GO_IMAGE=golang:1.27.4-alpine
./scripts/build-css.sh internal/web/assets/input.css internal/web/assets/style.css
# 构建号用时间，每次编译都不同，SessionStart 钩子靠它发现页面服务是旧程序
BUILD=$(date -u +%Y%m%d%H%M%S)
docker run --rm -v "$PWD":/src -w /src \
  -v hourensou-gomod:/go/pkg/mod -v hourensou-gocache:/root/.cache/go-build \
  -e CGO_ENABLED=0 -e GOOS=darwin -e GOARCH=arm64 "$GO_IMAGE" \
  go build -trimpath -ldflags "-s -w -X main.build=$BUILD" -o bin/hourensou .
echo "built bin/hourensou ($BUILD)"
