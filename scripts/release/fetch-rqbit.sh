#!/usr/bin/env bash
# 按 scripts/release/rqbit.lock 下载并校验 rqbit 边车二进制：
#   dist/rqbit/MacOS_universal/rqbit
#   dist/rqbit/Linux_{x86_64,arm64}/rqbit
#   dist/rqbit/Windows_x86_64/rqbit.exe
# 用法：fetch-rqbit.sh [<goos> <goarch>]   （也可通过 TARGET_OS / TARGET_ARCH 传入）
# 由 .goreleaser.yaml 各 build 的 pre hook 调用；缓存目录默认 dist/cache/。
# lock 里 version 为空时只写说明文件并成功返回（不捆绑 rqbit）；sha256 不符立即失败。
set -euo pipefail

goos=${1:-${TARGET_OS:?goos}}
goarch=${2:-${TARGET_ARCH:?goarch}}
root=$(cd "$(dirname "$0")/../.." && pwd)
lock="$root/scripts/release/rqbit.lock"
cache="${NAGARE_RQBIT_CACHE_DIR:-$root/dist/cache}"
base="$root/dist/rqbit"

lock_get() { grep -E "^$1=" "$lock" | head -1 | cut -d= -f2-; }
sha256_of() { if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi; }
os_name() { case "$1" in darwin) echo MacOS;; linux) echo Linux;; windows) echo Windows;; *) echo "未知 GOOS：$1" >&2; exit 1;; esac; }
arch_name() { case "$1" in amd64) echo x86_64;; arm64) echo arm64;; *) echo "未知 GOARCH：$1" >&2; exit 1;; esac; }

version=$(lock_get version)

mkdir -p "$root/dist"
lockdir="$root/dist/.rqbit.lock"
for _ in $(seq 1 600); do mkdir "$lockdir" 2>/dev/null && break; sleep 1; done
[ -d "$lockdir" ] || { echo "等待 fetch-rqbit 锁超时" >&2; exit 1; }
trap 'ec=$?; rmdir "$lockdir" 2>/dev/null || true; exit "$ec"' EXIT

os=$(os_name "$goos")
ar=$(arch_name "$goarch")
if [ "$goos" = darwin ]; then
  dest="$base/MacOS_universal"
  lock_key="sha256_MacOS_universal"
  asset="rqbit-osx-universal"
  out_name="rqbit"
elif [ "$goos" = linux ]; then
  dest="$base/Linux_${ar}"
  lock_key="sha256_Linux_${ar}"
  asset="rqbit-linux-${goarch}"
  out_name="rqbit"
elif [ "$goos" = windows ]; then
  if [ "$goarch" != amd64 ]; then
    echo "暂不支持 Windows 架构：$goarch" >&2
    exit 1
  fi
  dest="$base/Windows_${ar}"
  lock_key="sha256_Windows_${ar}"
  asset="rqbit.exe"
  out_name="rqbit.exe"
fi

rm -rf "$dest"
mkdir -p "$dest" "$cache"

if [ -z "$version" ]; then
  echo "::warning::rqbit.lock 未钉版本，本次 ${os}_${ar} 构建不捆绑 rqbit（运行时回落内置 anacrolix）"
  printf '本次构建未捆绑 rqbit。\n' > "$dest/README.txt"
  exit 0
fi

want=$(lock_get "$lock_key")
[ -n "$want" ] || { echo "rqbit.lock 缺少 ${lock_key}" >&2; exit 1; }

url="${NAGARE_RQBIT_ASSET_BASE:-https://github.com/ikatson/rqbit/releases/download/v${version}}/${asset}"
file="$cache/rqbit-${version}-${asset}"
if [ ! -f "$file" ] || [ "$(sha256_of "$file")" != "$want" ]; then
  echo "==> 下载：$url"
  part="$file.part.$$"
  curl -fsSL --retry 3 --retry-delay 2 -o "$part" "$url"
  got=$(sha256_of "$part")
  if [ "$got" != "$want" ]; then
    rm -f "$part"
    echo "sha256 校验失败：${asset}（期望 ${want}，实际 ${got}）" >&2
    exit 1
  fi
  mv "$part" "$file"
else
  echo "==> 缓存命中：$asset"
fi

cp "$file" "$dest/$out_name"
chmod 755 "$dest/$out_name"
