#!/usr/bin/env bash
# Build libnagare_rqbit.so for Android (arm64-v8a / x86_64) with 16 KB ELF LOAD alignment.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
crate_dir="$root/rust/nagare-rqbit"
out_jni_dir="$root/android/app/src/main/jniLibs"
min_sdk="${ANDROID_MIN_SDK:-26}"
max_target_mb=10

if ! [[ "$min_sdk" =~ ^[0-9]+$ ]] || (( min_sdk < 26 )); then
  echo "error: ANDROID_MIN_SDK must be an integer >= 26 (got '$min_sdk')" >&2
  exit 2
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "error: python3 is required for ELF alignment verification" >&2
  exit 2
fi

abis=("$@")
if [[ ${#abis[@]} -eq 0 ]]; then
  abis=("arm64-v8a" "x86_64")
fi

ndk="${ANDROID_NDK_HOME:-${ANDROID_NDK_LATEST_HOME:-${ANDROID_NDK_ROOT:-}}}"
if [[ -z "$ndk" || ! -d "$ndk" ]]; then
  echo "error: ANDROID_NDK_HOME (or ANDROID_NDK_ROOT) pointing to NDK r27+ is required" >&2
  exit 2
fi
if ! command -v cargo-ndk >/dev/null 2>&1; then
  echo "error: cargo-ndk is required (install via cargo install cargo-ndk)" >&2
  exit 2
fi

prebuilt_dirs=("$ndk"/toolchains/llvm/prebuilt/*)
if [[ ! -d "${prebuilt_dirs[0]:-}" ]]; then
  echo "error: NDK llvm prebuilt directory not found under $ndk/toolchains/llvm/prebuilt" >&2
  exit 2
fi
llvm_bin="${prebuilt_dirs[0]}/bin"
readelf_bin="$llvm_bin/llvm-readelf"
strip_bin="$llvm_bin/llvm-strip"
if [[ ! -x "$readelf_bin" || ! -x "$strip_bin" ]]; then
  echo "error: llvm-readelf / llvm-strip not found under $llvm_bin" >&2
  exit 2
fi

export RUSTFLAGS="${RUSTFLAGS:-} -C link-arg=-Wl,-z,max-page-size=16384"

mkdir -p "$out_jni_dir"
for abi in "${abis[@]}"; do
  case "$abi" in
    arm64-v8a|x86_64) ;;
    *)
      echo "error: unsupported ABI '$abi' (expected arm64-v8a or x86_64)" >&2
      exit 2
      ;;
  esac
done

(
  cd "$crate_dir"
  args=()
  for abi in "${abis[@]}"; do
    args+=(-t "$abi")
  done
  cargo ndk "${args[@]}" -P "$min_sdk" -o "$out_jni_dir" build --locked --release --lib
)

for abi in "${abis[@]}"; do
  so="$out_jni_dir/$abi/libnagare_rqbit.so"
  if [[ ! -f "$so" ]]; then
    echo "error: missing expected output $so" >&2
    exit 1
  fi
  "$strip_bin" --strip-unneeded "$so"

  # Use -W (wide single-line output) so every PT_LOAD row is parsed independently.
  if ! "$readelf_bin" -lW "$so" | python3 -c '
import re, sys
loads = []
for line in sys.stdin:
    s = line.strip()
    if not re.match(r"^LOAD\s+", s):
        continue
    tokens = s.split()
    align_tok = tokens[-1]
    if not re.fullmatch(r"0x[0-9a-fA-F]+", align_tok):
        raise SystemExit(f"could not parse PT_LOAD alignment token: {align_tok!r}")
    align = int(align_tok, 16)
    if align <= 0 or (align & (align - 1)) != 0:
        raise SystemExit(f"PT_LOAD alignment is not a power of 2: {hex(align)}")
    loads.append(align)
if not loads:
    raise SystemExit("no PT_LOAD segments found")
bad = [hex(a) for a in loads if a < 0x4000]
if bad:
    raise SystemExit(f"PT_LOAD alignment < 16 KB (0x4000): {bad}")
print(f"LOAD alignments ok ({len(loads)} segments, min={hex(min(loads))})")
'; then
    echo "error: 16 KB page-size alignment check failed for $so" >&2
    exit 1
  fi

  size_bytes="$(wc -c < "$so" | tr -d ' ')"
  if ! [[ "$size_bytes" =~ ^[0-9]+$ ]]; then
    echo "error: unable to determine size of $so" >&2
    exit 1
  fi
  size_mb="$(python3 -c 'import sys; print(f"{int(sys.argv[1])/(1024*1024):.2f}")' "$size_bytes")"
  echo "$abi: $so ($size_mb MiB stripped)"
  if (( size_bytes > max_target_mb * 1024 * 1024 )); then
    echo "warning: $abi libnagare_rqbit.so (${size_mb} MiB) exceeds ${max_target_mb} MiB target" >&2
  fi
done
