#!/usr/bin/env bash
# build.sh — 三平台 c-shared 产物（本地与 CI 同一套命令）
#
# 用法:
#   ./build.sh              # 版本取 git describe，产物放 dist/release/
#   ./build.sh 3.0.5        # 指定版本
#   ./build.sh 3.0.5 --no-strip   # 保留符号表（仅排障用）
#
# -s -w 是默认行为：发布产物一律 strip，本地与 CI 必须一致。
#
# 依赖: go 1.26+, zig 0.14+（zig 用于交叉编译 CGO 目标）
set -euo pipefail

VERSION="${1:-}"
if [ -z "$VERSION" ]; then
  VERSION=$(git describe --tags --always --dirty 2>/dev/null | sed 's/^v//' || echo "0.0.0-dev")
fi
# Strip is the default; --no-strip is an explicit opt-out for debugging only.
STRIP="-s -w"
for a in "$@"; do [ "$a" = "--no-strip" ] && STRIP=""; done

OUT_DIR="${OUT_DIR:-dist/release}"
mkdir -p "$OUT_DIR"

if ! command -v zig >/dev/null 2>&1; then
  echo "error: zig not found (needed for CGO cross-compilation)" >&2
  exit 1
fi

LDFLAGS="${STRIP:+$STRIP }-X main.pluginVersion=${VERSION}"

build() {
  local goos="$1" goarch="$2" cctarget="$3" ext="$4"
  local art="${OUT_DIR}/workbuddy-${VERSION}-${goos}-${goarch}.${ext}"
  echo "==> ${goos}/${goarch} -> ${art}"
  CGO_ENABLED=1 GOOS="$goos" GOARCH="$goarch" CC="zig cc -target $cctarget" \
    go build -buildmode=c-shared -ldflags "$LDFLAGS" -o "$art" .
  rm -f "${art%.*}.h" # generated header next to the artifact; not shipped
}

build windows amd64 x86_64-windows-gnu dll
build linux   amd64 x86_64-linux-gnu   so
build linux   arm64 aarch64-linux-gnu  so

echo
echo "==> done (version ${VERSION})"
ls -l "$OUT_DIR"/workbuddy-${VERSION}-* 2>/dev/null