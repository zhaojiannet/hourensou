#!/bin/sh
# 用 Tailwind 官方单文件程序在容器里生成 CSS，本机不装 Node 和 tailwindcss
set -eu
cd "$(dirname "$0")/.."

TW_VERSION=v4.3.5
IN=${1:-internal/web/assets/input.css}
OUT=${2:-internal/web/assets/style.css}

docker run --rm -v "$PWD":/src -w /src -e TW_VERSION="$TW_VERSION" alpine:3.24 sh -eu -c '
  # musl 版依赖 libstdc++，alpine 默认没有
  apk add --no-cache -q libstdc++
  case "$(uname -m)" in
    aarch64) asset=tailwindcss-linux-arm64-musl ;;
    x86_64) asset=tailwindcss-linux-x64-musl ;;
    *) echo "unsupported arch: $(uname -m)" >&2; exit 1 ;;
  esac
  bin=.cache/$asset-$TW_VERSION
  if [ ! -x "$bin" ]; then
    mkdir -p .cache
    base=https://github.com/tailwindlabs/tailwindcss/releases/download/$TW_VERSION
    wget -qO /tmp/tw "$base/$asset"
    wget -qO /tmp/sums "$base/sha256sums.txt"
    want=$(grep " \./$asset\$" /tmp/sums | cut -d" " -f1)
    got=$(sha256sum /tmp/tw | cut -d" " -f1)
    if [ -z "$want" ] || [ "$want" != "$got" ]; then
      echo "checksum mismatch for $asset: want=$want got=$got" >&2
      exit 1
    fi
    install -m 755 /tmp/tw "$bin"
  fi
  "$bin" -i "'"$IN"'" -o "'"$OUT"'" --minify
'
