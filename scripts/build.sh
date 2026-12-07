#!/bin/sh
# 本机不装 Go，在容器里编译。程序放在 libexec/hourensou，bin/hourensou 找到它就不去 Release 下载
set -eu
cd "$(dirname "$0")/.."

GO_IMAGE=golang:1.27.4-alpine
./scripts/build-css.sh internal/web/assets/input.css internal/web/assets/style.css
# 构建号用时间，每次编译都不同，SessionStart 钩子靠它发现页面服务是旧程序
BUILD=$(date -u +%Y%m%d%H%M%S)
docker run --rm -v "$PWD":/src -w /src \
  -v hourensou-gomod:/go/pkg/mod -v hourensou-gocache:/root/.cache/go-build \
  -e CGO_ENABLED=0 -e GOOS=darwin -e GOARCH=arm64 "$GO_IMAGE" \
  go build -trimpath -ldflags "-s -w -X main.build=$BUILD" -o libexec/hourensou .
echo "built libexec/hourensou ($BUILD)"
