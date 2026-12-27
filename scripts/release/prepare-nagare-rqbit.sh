#!/usr/bin/env bash
# Prepare the pinned upstream rqbit source tree under rust/nagare-rqbit/upstream/
# and verify/apply patches listed in scripts/release/nagare-rqbit.lock.
#
# Usage:
#   scripts/release/prepare-nagare-rqbit.sh [--test-patches]
#
# Never deletes an existing mismatched or dirty upstream directory.
set -euo pipefail

test_patches=0
for arg in "$@"; do
  case "$arg" in
    --test-patches) test_patches=1 ;;
    *)
      echo "Usage: $0 [--test-patches]" >&2
      exit 2
      ;;
  esac
done

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
lock="$root/scripts/release/nagare-rqbit.lock"
patch_dir="$root/scripts/release/patches/rqbit"
upstream_dir="$root/rust/nagare-rqbit/upstream"
stamp_file="$upstream_dir/.nagare-prepared"

[[ -f "$lock" ]] || { echo "error: missing lockfile $lock" >&2; exit 1; }

lock_get() {
  (grep -E "^$1=" "$lock" || true) | head -1 | cut -d= -f2- | tr -d '[:space:]'
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

upstream_repo="$(lock_get upstream_repo)"
upstream_tag="$(lock_get upstream_tag)"
upstream_commit="$(lock_get upstream_commit)"

[[ -n "$upstream_repo" && -n "$upstream_tag" && -n "$upstream_commit" ]] || {
  echo "error: incomplete upstream fields in $lock" >&2
  exit 1
}
case "$upstream_repo" in
  https://*) ;;
  *)
    echo "error: upstream_repo must use https:// (got '$upstream_repo')" >&2
    exit 1
    ;;
esac

patch_files=()
patch_hashes=()
idx=1
while true; do
  pf="$(lock_get "patch_${idx}_file")"
  ph="$(lock_get "patch_${idx}_sha256")"
  if [[ -z "$pf" && -z "$ph" ]]; then
    break
  fi
  if [[ -z "$pf" || -z "$ph" ]]; then
    echo "error: incomplete patch_${idx} entry in $lock" >&2
    exit 1
  fi
  if [[ "$pf" == */* || "$pf" == *".."* || "$pf" == "." ]]; then
    echo "error: unsafe patch filename '$pf' in $lock" >&2
    exit 1
  fi
  patch_path="$patch_dir/$pf"
  [[ -f "$patch_path" ]] || { echo "error: missing patch file $patch_path" >&2; exit 1; }
  got_sha="$(sha256_of "$patch_path")"
  if [[ "$got_sha" != "$ph" ]]; then
    echo "error: sha256 mismatch for $patch_path (want $ph, got $got_sha)" >&2
    exit 1
  fi
  patch_files+=("$patch_path")
  patch_hashes+=("$pf:$ph")
  idx=$((idx + 1))
done

expected_stamp="commit=$upstream_commit"
for entry in "${patch_hashes[@]}"; do
  expected_stamp+=$'\n'"patch=$entry"
done

if [[ -L "$upstream_dir" ]]; then
  echo "error: $upstream_dir is a symlink; refusing to modify or delete it" >&2
  exit 1
fi
if [[ -e "$upstream_dir" ]]; then
  if [[ ! -d "$upstream_dir/.git" ]]; then
    echo "error: $upstream_dir exists but is not a git checkout; refusing to modify or delete it" >&2
    exit 1
  fi
  actual_commit="$(git -C "$upstream_dir" rev-parse HEAD 2>/dev/null || true)"
  if [[ "$actual_commit" != "$upstream_commit" ]]; then
    echo "error: $upstream_dir is at commit '${actual_commit}', expected '${upstream_commit}'; refusing to modify or delete it" >&2
    exit 1
  fi
  if [[ -f "$stamp_file" ]]; then
    actual_stamp="$(cat "$stamp_file")"
    if [[ "$actual_stamp" != "$expected_stamp" ]]; then
      echo "error: $upstream_dir stamp does not match $lock; refusing to modify or delete it" >&2
      exit 1
    fi
    echo "OK: $upstream_dir already prepared at $upstream_commit"
  else
    # Allow adopting a clean matching checkout without stamp, but refuse dirty mismatched trees.
    if [[ -n "$(git -C "$upstream_dir" status --porcelain)" ]]; then
      echo "error: $upstream_dir has uncommitted or untracked changes without $stamp_file; refusing to modify or delete it" >&2
      exit 1
    fi
    for p in "${patch_files[@]}"; do
      git -C "$upstream_dir" apply --check "$p" || {
        echo "error: patch check failed in $upstream_dir for $p" >&2
        exit 1
      }
    done
    for p in "${patch_files[@]}"; do
      git -C "$upstream_dir" apply "$p"
    done
    printf '%s\n' "$expected_stamp" > "$stamp_file"
    echo "OK: applied patches to existing $upstream_dir at $upstream_commit"
  fi
else
  mkdir -p "$(dirname "$upstream_dir")"
  git clone --quiet --depth 1 --branch "$upstream_tag" -- "$upstream_repo" "$upstream_dir"
  actual_commit="$(git -C "$upstream_dir" rev-parse HEAD)"
  if [[ "$actual_commit" != "$upstream_commit" ]]; then
    echo "error: cloned commit '$actual_commit' does not match expected '$upstream_commit' at $upstream_dir" >&2
    exit 1
  fi
  for p in "${patch_files[@]}"; do
    git -C "$upstream_dir" apply --check "$p" || {
      echo "error: patch check failed in $upstream_dir for $p" >&2
      exit 1
    }
  done
  for p in "${patch_files[@]}"; do
    git -C "$upstream_dir" apply "$p"
  done
  printf '%s\n' "$expected_stamp" > "$stamp_file"
  echo "OK: cloned and patched $upstream_dir at $upstream_commit"
fi

if [[ "$test_patches" -eq 1 ]]; then
  echo "==> Running patched librqbit tests"
  cargo test \
    --manifest-path "$upstream_dir/Cargo.toml" \
    --locked \
    -p librqbit \
    --no-default-features \
    --features rust-tls,http-api \
    --lib \
    -- \
    chunk_tracker::tests \
    piece_tracker::tests \
    http_api::handlers::tests
fi
