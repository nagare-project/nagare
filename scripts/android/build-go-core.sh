#!/usr/bin/env bash
# Cross-compiles internal/mobile into Android shared libraries (libnagarecore.so)
# under android/app/src/main/jniLibs/<abi>/.
#
# Usage:
#   ANDROID_NDK_HOME=/path/to/ndk scripts/android/build-go-core.sh [abi ...]
# Default ABIs: arm64-v8a x86_64
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO_ROOT"

API_LEVEL="${ANDROID_API_LEVEL:-26}"
NDK_DIR="${ANDROID_NDK_HOME:-${ANDROID_NDK_LATEST_HOME:-${ANDROID_NDK_ROOT:-}}}"

if [ -z "$NDK_DIR" ] || [ ! -d "$NDK_DIR" ]; then
	echo "error: ANDROID_NDK_HOME is not set or does not exist (got: '${NDK_DIR}')" >&2
	exit 1
fi

detect_host_tag() {
	local prebuilt_root="$NDK_DIR/toolchains/llvm/prebuilt"
	local os arch
	os="$(uname -s)"
	arch="$(uname -m)"

	case "$os" in
	Linux)
		if [ -d "$prebuilt_root/linux-x86_64" ]; then
			echo "linux-x86_64"
			return 0
		fi
		;;
	Darwin)
		if [ "$arch" = "arm64" ] && [ -d "$prebuilt_root/darwin-arm64" ]; then
			echo "darwin-arm64"
			return 0
		fi
		if [ -d "$prebuilt_root/darwin-x86_64" ]; then
			echo "darwin-x86_64"
			return 0
		fi
		;;
	esac

	echo "error: could not find LLVM prebuilt toolchain under $prebuilt_root for $os/$arch" >&2
	exit 1
}

HOST_TAG="$(detect_host_tag)"
TOOLCHAIN_BIN="$NDK_DIR/toolchains/llvm/prebuilt/$HOST_TAG/bin"

if [ $# -gt 0 ]; then
	ABIS=("$@")
else
	ABIS=(arm64-v8a x86_64)
fi

for abi in "${ABIS[@]}"; do
	goarch=""
	goarm=""
	clang_prefix=""
	case "$abi" in
	arm64-v8a)
		goarch="arm64"
		clang_prefix="aarch64-linux-android${API_LEVEL}-clang"
		;;
	x86_64)
		goarch="amd64"
		clang_prefix="x86_64-linux-android${API_LEVEL}-clang"
		;;
	armeabi-v7a)
		goarch="arm"
		goarm="7"
		clang_prefix="armv7a-linux-androideabi${API_LEVEL}-clang"
		;;
	*)
		echo "error: unsupported Android ABI '$abi' (supported: arm64-v8a, x86_64, armeabi-v7a)" >&2
		exit 1
		;;
	esac

	cc_path="$TOOLCHAIN_BIN/$clang_prefix"
	cxx_path="${cc_path}++"
	if [ ! -x "$cc_path" ]; then
		echo "error: NDK compiler not found or not executable: $cc_path" >&2
		exit 1
	fi
	if [ ! -x "$cxx_path" ]; then
		echo "error: NDK C++ compiler not found or not executable: $cxx_path" >&2
		exit 1
	fi

	out_dir="android/app/src/main/jniLibs/$abi"
	out_so="$out_dir/libnagarecore.so"
	mkdir -p "$out_dir"

	echo "==> Building $out_so (GOOS=android GOARCH=$goarch API=$API_LEVEL)"
	if [ -n "$goarm" ]; then
		CGO_ENABLED=1 \
			GOOS=android \
			GOARCH="$goarch" \
			GOARM="$goarm" \
			CC="$cc_path" \
			CXX="$cxx_path" \
			CGO_LDFLAGS="-static-libstdc++" \
			go build -buildmode=c-shared -trimpath -ldflags "-s -w -checklinkname=0" -o "$out_so" ./internal/mobile/cshared
	else
		CGO_ENABLED=1 \
			GOOS=android \
			GOARCH="$goarch" \
			CC="$cc_path" \
			CXX="$cxx_path" \
			CGO_LDFLAGS="-static-libstdc++" \
			go build -buildmode=c-shared -trimpath -ldflags "-s -w -checklinkname=0" -o "$out_so" ./internal/mobile/cshared
	fi

	# Keep jniLibs clean so AGP only packages .so binaries.
	rm -f "$out_dir/libnagarecore.h"

	# Fallback: if libnagarecore.so still dynamically requires libc++_shared.so, bundle it alongside.
	if [ -x "$TOOLCHAIN_BIN/llvm-readelf" ] && "$TOOLCHAIN_BIN/llvm-readelf" -d "$out_so" | grep -q "libc++_shared.so"; then
		stl_so="$("$cxx_path" -print-file-name=libc++_shared.so)"
		if [ -f "$stl_so" ]; then
			echo "==> Bundling $stl_so into $out_dir/"
			cp "$stl_so" "$out_dir/libc++_shared.so"
		else
			echo "error: $out_so requires libc++_shared.so but could not locate it via $cxx_path" >&2
			exit 1
		fi
	fi
done

echo "Done: built libnagarecore.so for ${ABIS[*]}"
