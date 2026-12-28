#!/usr/bin/env bash
# 用 makensis 把 nagare.exe + 内置 mpv + WebView2 bootstrapper 打成按用户安装的 NSIS 安装包。
# 由 .goreleaser.yaml 的 windows build post hook 调用（fetch-mpv.sh 已先把 mpv 放到 dist/mpv-win）。
# 用法：scripts/windows/build-installer.sh <nagare.exe 路径> <版本> <输出目录>
# 产物：<输出目录>/nagare-<版本>_Windows_x86_64-setup.exe
set -euo pipefail

if [ $# -ne 3 ]; then
  echo "用法：$0 <nagare.exe 路径> <版本> <输出目录>" >&2
  exit 2
fi
exe=$1
version=$2
mkdir -p "$3"
out=$(cd "$3" && pwd)
root=$(cd "$(dirname "$0")/../.." && pwd)
mpv_dir="$root/dist/mpv-win"

command -v makensis >/dev/null || { echo "缺少 makensis（brew install makensis / apt install nsis）" >&2; exit 1; }
[ -f "$exe" ] || { echo "nagare.exe 不存在：$exe" >&2; exit 1; }
[ -f "$mpv_dir/mpv.exe" ] || { echo "缺少 $mpv_dir/mpv.exe，先跑 scripts/windows/fetch-mpv.sh" >&2; exit 1; }

# VIProductVersion 只认 a.b.c.d 四段数字：取版本号开头的 a.b.c，snapshot 的 -next 之类后缀丢掉。
numeric=$(printf '%s' "$version" | grep -oE '^[0-9]+\.[0-9]+\.[0-9]+' || true)
[ -n "$numeric" ] || numeric="0.0.0"

stage=$(mktemp -d)
# trap 里要显式保住退出码：bash 3.2（macOS runner 自带的就是它）在 EXIT trap
# 跑完之后会用 trap 的退出码顶掉脚本自己的 —— 脚本失败了 CI 却是绿的。
trap 'ec=$?; rm -rf "$stage"; exit "$ec"' EXIT
cp "$exe" "$stage/nagare.exe"
# 许可证页用 RichEdit 显示，CRLF 才能正确换行
sed 's/$/\r/' "$root/LICENSE" > "$stage/LICENSE.txt"
cp "$root/THIRD_PARTY_NOTICES.md" "$stage/"
cp -R "$mpv_dir" "$stage/mpv"
# 捆绑的 Nagare Source 插件：nagare.exe 旁边的 nagare-source\，Go 侧按这个相对位置探测
plugin_dir="$root/dist/source-plugin/Windows_x86_64"
[ -d "$plugin_dir" ] || { echo "缺少 ${plugin_dir}，先跑 scripts/release/fetch-source-plugin.sh windows amd64" >&2; exit 1; }
cp -R "$plugin_dir" "$stage/nagare-source"
# 捆绑的 rqbit 磁力引擎：nagare.exe 旁边的 rqbit.exe（rqbit.lock 未钉版本时不存在，运行时回落内置引擎）
rqbit_lock="$root/scripts/release/rqbit.lock"
rqbit_version=""
if [ -f "$rqbit_lock" ]; then
  rqbit_version=$(grep -E '^version=' "$rqbit_lock" | head -1 | cut -d= -f2- | tr -d '[:space:]' || true)
fi
rqbit_dir="$root/dist/rqbit/Windows_x86_64"
[ -d "$rqbit_dir" ] || { echo "缺少 ${rqbit_dir}，先跑 scripts/release/fetch-rqbit.sh windows amd64" >&2; exit 1; }
if [ -f "$rqbit_dir/rqbit.exe" ]; then
  cp "$rqbit_dir/rqbit.exe" "$stage/rqbit.exe"
elif [ -n "$rqbit_version" ] && [ "${NAGARE_ALLOW_MISSING_RQBIT:-0}" != "1" ]; then
  echo "rqbit.lock 已钉版本（${rqbit_version}），但缺少 $rqbit_dir/rqbit.exe；先跑 scripts/release/fetch-rqbit.sh windows amd64" >&2
  exit 1
fi
# 可选捆绑新版双会话运行时 nagare-rqbit.exe（与旧 rqbit.exe 分离）
v2_exe_default="$root/rust/nagare-rqbit/target/release/nagare-rqbit.exe"
v2_exe="${NAGARE_RQBIT_V2_WIN_BIN:-$v2_exe_default}"
if [ -n "${NAGARE_RQBIT_V2_WIN_BIN:-}" ]; then
  if [ -L "$v2_exe" ] || [ ! -f "$v2_exe" ]; then
    echo "NAGARE_RQBIT_V2_WIN_BIN 无效或缺失：${v2_exe}" >&2
    exit 1
  fi
fi
if [ ! -L "$v2_exe" ] && [ -f "$v2_exe" ]; then
  cp -- "$v2_exe" "$stage/nagare-rqbit.exe"
fi
# WebView2 Evergreen Bootstrapper（fetch-webview2.sh 钉了 sha256）：两处注册表都没有运行时，安装时才跑它
webview2="$root/dist/webview2/MicrosoftEdgeWebview2Setup.exe"
[ -f "$webview2" ] || { echo "缺少 $webview2，先跑 scripts/windows/fetch-webview2.sh" >&2; exit 1; }
cp "$webview2" "$stage/"

outfile="$out/nagare-${version}_Windows_x86_64-setup.exe"
rm -f "$outfile"
echo "==> makensis → $outfile"
makensis -V2 -INPUTCHARSET UTF8 \
  -DVERSION="$version" \
  -DVERSION_NUMERIC="$numeric.0" \
  -DSRCDIR="$stage" \
  -DICON="$root/packaging/icon/nagare.ico" \
  -DOUTFILE="$outfile" \
  "$root/scripts/windows/nagare.nsi"
ls -la "$outfile"
