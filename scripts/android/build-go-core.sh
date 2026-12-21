#!/usr/bin/env bash
# Cross-compiles internal/mobile into Android shared libraries (libnagarecore.so)
# under android/app/src/main/jniLibs/<abi>/, and when scripts/release/source-plugin.lock
# pins a version, also bundles the Android-native Nagare Source engine
# (libnagare_source.so) and BT-only rules repo into Android assets.
#
# Usage:
#   ANDROID_NDK_HOME=/path/to/ndk scripts/android/build-go-core.sh [abi ...]
# Default ABIs: arm64-v8a x86_64
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO_ROOT"

API_LEVEL="${ANDROID_API_LEVEL:-26}"
NDK_DIR="${ANDROID_NDK_HOME:-${ANDROID_NDK_LATEST_HOME:-${ANDROID_NDK_ROOT:-}}}"
PLUGIN_LOCK="$REPO_ROOT/scripts/release/source-plugin.lock"
PLUGIN_CACHE="${NAGARE_PLUGIN_CACHE_DIR:-$REPO_ROOT/dist/cache}"
BUNDLED_ASSETS_DIR="$REPO_ROOT/android/app/src/main/assets/nagare-source"

if [ -z "$NDK_DIR" ] || [ ! -d "$NDK_DIR" ]; then
	echo "error: ANDROID_NDK_HOME is not set or does not exist (got: '${NDK_DIR}')" >&2
	exit 1
fi

lock_get() {
	(grep -E "^$1=" "$PLUGIN_LOCK" || true) | head -1 | cut -d= -f2-
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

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

PLUGIN_VERSION=""
PLUGIN_SRC_DIR=""
PLUGIN_TMP_DIR=""
PLUGIN_PART_FILE=""
FETCHED_REPO=""
cleanup() {
	if [ -n "$PLUGIN_PART_FILE" ] && [ -f "$PLUGIN_PART_FILE" ]; then
		rm -f "$PLUGIN_PART_FILE"
	fi
	if [ -n "$PLUGIN_TMP_DIR" ] && [ -d "$PLUGIN_TMP_DIR" ]; then
		rm -rf "$PLUGIN_TMP_DIR"
	fi
}
trap cleanup EXIT

if [ -f "$PLUGIN_LOCK" ]; then
	PLUGIN_VERSION="$(lock_get version)"
fi

if [ -n "$PLUGIN_VERSION" ]; then
	echo "==> Preparing bundled Nagare Source v${PLUGIN_VERSION} (BT-only repo + Android source archive)"
	bash "$REPO_ROOT/scripts/release/fetch-source-plugin.sh" linux arm64

	FETCHED_REPO="$REPO_ROOT/dist/source-plugin/Linux_arm64/repo"
	if [ ! -f "$FETCHED_REPO/schema/source-v1.schema.json" ]; then
		echo "error: fetched source-plugin repo missing schema/source-v1.schema.json" >&2
		exit 1
	fi
	if [ -e "$FETCHED_REPO/sources/web" ] || [ -e "$FETCHED_REPO/sources/upstreams" ]; then
		echo "error: refusing to bundle online rules into Android APK" >&2
		exit 1
	fi

	want_src_sha="$(lock_get sha256_source)"
	if [ -z "$want_src_sha" ]; then
		echo "error: scripts/release/source-plugin.lock missing sha256_source for Android build" >&2
		exit 1
	fi
	src_asset="nagare-source-${PLUGIN_VERSION}.tar.gz"
	src_url="${NAGARE_PLUGIN_ASSET_BASE:-https://github.com/nagare-project/Nagare_Source/releases/download/v${PLUGIN_VERSION}}/${src_asset}"
	mkdir -p "$PLUGIN_CACHE"
	src_file="$PLUGIN_CACHE/$src_asset"
	if [ ! -f "$src_file" ] || [ "$(sha256_of "$src_file")" != "$want_src_sha" ]; then
		echo "==> Downloading $src_url"
		PLUGIN_PART_FILE="$src_file.part.$$"
		curl -fsSL --retry 3 --retry-delay 2 -o "$PLUGIN_PART_FILE" "$src_url"
		got_src_sha="$(sha256_of "$PLUGIN_PART_FILE")"
		if [ "$got_src_sha" != "$want_src_sha" ]; then
			rm -f "$PLUGIN_PART_FILE"
			PLUGIN_PART_FILE=""
			echo "error: sha256 mismatch for ${src_asset} (want ${want_src_sha}, got ${got_src_sha})" >&2
			exit 1
		fi
		mv "$PLUGIN_PART_FILE" "$src_file"
		PLUGIN_PART_FILE=""
	else
		echo "==> Cache hit: $src_asset"
	fi

	PLUGIN_TMP_DIR="$(mktemp -d)"
	tar -xzf "$src_file" -C "$PLUGIN_TMP_DIR"
	PLUGIN_SRC_DIR="$(find "$PLUGIN_TMP_DIR" -mindepth 1 -maxdepth 1 -type d | head -1)"
	if [ -z "$PLUGIN_SRC_DIR" ] || [ ! -f "$PLUGIN_SRC_DIR/go.mod" ]; then
		echo "error: unexpected source archive layout in $src_asset" >&2
		exit 1
	fi
else
	rm -rf "$BUNDLED_ASSETS_DIR"
	rm -f android/app/src/main/jniLibs/*/libnagare_source.so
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

	out_source_so="$REPO_ROOT/$out_dir/libnagare_source.so"
	if [ -n "$PLUGIN_SRC_DIR" ]; then
		echo "==> Building $out_dir/libnagare_source.so (Nagare Source v${PLUGIN_VERSION}, GOOS=android GOARCH=$goarch API=$API_LEVEL)"
		if [ -n "$goarm" ]; then
			(
				cd "$PLUGIN_SRC_DIR"
				CGO_ENABLED=1 \
					GOOS=android \
					GOARCH="$goarch" \
					GOARM="$goarm" \
					CC="$cc_path" \
					CXX="$cxx_path" \
					go build -trimpath -ldflags "-s -w -X main.version=${PLUGIN_VERSION}" -o "$out_source_so" ./cmd/nagare-source
			)
		else
			(
				cd "$PLUGIN_SRC_DIR"
				CGO_ENABLED=1 \
					GOOS=android \
					GOARCH="$goarch" \
					CC="$cc_path" \
					CXX="$cxx_path" \
					go build -trimpath -ldflags "-s -w -X main.version=${PLUGIN_VERSION}" -o "$out_source_so" ./cmd/nagare-source
			)
		fi
		chmod 755 "$out_source_so"
		if [ -x "$TOOLCHAIN_BIN/llvm-readelf" ] && "$TOOLCHAIN_BIN/llvm-readelf" -d "$out_source_so" | grep -q "libc++_shared.so"; then
			stl_so="$("$cxx_path" -print-file-name=libc++_shared.so)"
			if [ -f "$stl_so" ]; then
				cp "$stl_so" "$out_dir/libc++_shared.so"
			else
				echo "error: $out_source_so requires libc++_shared.so but could not locate it via $cxx_path" >&2
				exit 1
			fi
		fi
	else
		rm -f "$out_source_so"
	fi
done

if [ -n "$PLUGIN_SRC_DIR" ]; then
	rm -rf "$BUNDLED_ASSETS_DIR"
	mkdir -p "$BUNDLED_ASSETS_DIR"
	cp -R "$FETCHED_REPO" "$BUNDLED_ASSETS_DIR/repo"
	printf '%s\n' "$PLUGIN_VERSION" > "$BUNDLED_ASSETS_DIR/version.txt"
fi

echo "Done: built Android native artifacts for ${ABIS[*]}"
