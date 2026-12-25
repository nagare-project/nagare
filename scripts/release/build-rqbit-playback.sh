#!/usr/bin/env bash
set -euo pipefail

# Build a local rqbit sidecar with the playback scheduler patch.
# Usage: scripts/release/build-rqbit-playback.sh [output-directory]
if [[ $# -gt 1 ]]; then
  echo "Usage: $0 [output-directory]" >&2
  exit 2
fi

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
output="${1:-$root/dist/rqbit-playback}"
revision=4309d38769ef93f6ee4f01a1ab147009a197fa8f
patch="$root/scripts/release/patches/rqbit/0001-prioritize-playback-stream.patch"

mkdir -p "$output"
output="$(cd "$output" && pwd)"
build_dir="$(mktemp -d "$output/build.XXXXXX")"
git clone --quiet --depth 1 --branch v9.1.0 https://github.com/ikatson/rqbit.git "$build_dir/source"
actual_revision="$(git -C "$build_dir/source" rev-parse HEAD)"
if [[ "$actual_revision" != "$revision" ]]; then
  echo "Unexpected rqbit revision: $actual_revision" >&2
  exit 1
fi
git -C "$build_dir/source" apply "$patch"

target_dir="${CARGO_TARGET_DIR:-$build_dir/source/target}"
mkdir -p "$target_dir"
target_dir="$(cd "$target_dir" && pwd)"
(
  cd "$build_dir/source"
  cargo build --locked --target-dir "$target_dir" --profile release-github -p rqbit --no-default-features --features rust-tls
)
binary=rqbit
case "$(uname -s)" in
  MSYS*|MINGW*|CYGWIN*) binary=rqbit.exe ;;
esac
install -m 755 "$target_dir/release-github/$binary" "$build_dir/$binary"
printf '%s\n' "$build_dir/$binary"
