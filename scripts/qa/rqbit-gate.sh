#!/usr/bin/env bash
# Quality gate runner for nagare-rqbit.
# PR-02 implements `fd` and `resume`; subsequent subcommands return non-zero until implemented.
set -euo pipefail

sub="${1:-}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

# Validate subcommand strictly BEFORE creating any output directory.
case "$sub" in
  fd|resume|commit|security|perf|package|all) ;;
  *)
    echo "Usage: $0 {fd|resume|commit|security|perf|package|all}" >&2
    exit 2
    ;;
esac

run_id="$(date -u +%Y%m%dT%H%M%SZ)-${sub}"
out_base="$root/dist/qa/rqbit"
out_dir="$out_base/$run_id"
if [[ -L "$out_base" || -L "$out_dir" ]]; then
  echo "error: refusing to write gate results through symlink" >&2
  exit 2
fi
mkdir -p "$out_dir"

commit="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
platform="$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m)"
lock_file="$root/scripts/release/nagare-rqbit.lock"
patch_digests="$(grep -E '^patch_[0-9]+_sha256=' "$lock_file" | cut -d= -f2- | paste -sd, - || true)"

write_result() {
  local scenario="$1" status="$2" actual="$3" threshold="$4" samples="$5" reason="${6:-}"
  python3 - "$out_dir/result.json" "$commit" "$patch_digests" "$platform" "$scenario" "$samples" "$actual" "$threshold" "$status" "$reason" <<'PY'
import json, os, sys
out, commit, digests, platform, scenario, samples, actual, threshold, status, reason = sys.argv[1:]
if os.path.islink(out):
    raise SystemExit("refusing to overwrite symlink result.json")
doc = {
    "commit": commit,
    "engine": "nagare-rqbit",
    "patchDigests": [d for d in digests.split(",") if d],
    "platform": platform,
    "scenario": scenario,
    "samples": int(samples),
    "actual": actual,
    "threshold": threshold,
    "status": status,
    "unrunReason": reason or None,
}
fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")
print(out)
PY
}

extract_metric() {
  local log_file="$1" key="$2"
  grep -E "^NAGARE_GATE_METRIC ${key}=" "$log_file" | tail -n 1 | sed -E "s/^NAGARE_GATE_METRIC ${key}=//" || true
}

case "$sub" in
  fd)
    log_file="$out_dir/test.log"
    (
      cd "$root/rust/nagare-rqbit"
      cargo test --locked --test fd_budget -- --nocapture
    ) | tee "$log_file"
    metric="$(extract_metric "$log_file" "fd_budget")"
    if [[ -z "$metric" ]]; then
      write_result "fd-budget-1001-files" "FAIL" "missing NAGARE_GATE_METRIC fd_budget" "peak_open>0 && peak_open<=64 desktop / <=32 android" 0 "test did not emit metric"
      exit 1
    fi
    write_result "fd-budget-1001-files" "PASS" "$metric" "peak_open>0 && peak_open<=64 desktop / <=32 android" 1
    ;;
  resume)
    log_file="$out_dir/test.log"
    (
      cd "$root/rust/nagare-rqbit"
      cargo test --locked --test crash_recovery -- --nocapture
    ) | tee "$log_file"
    metric="$(extract_metric "$log_file" "crash_recovery")"
    if [[ -z "$metric" ]]; then
      write_result "crash-recovery-256k-1m-4m" "FAIL" "missing NAGARE_GATE_METRIC crash_recovery" "|A-B|<=1 piece" 0 "test did not emit metric"
      exit 1
    fi
    write_result "crash-recovery-256k-1m-4m" "PASS" "$metric" "|A-B|<=1 piece" 3
    ;;
  commit)
    log_file="$out_dir/test.log"
    if [[ -L "$log_file" ]]; then
      echo "error: refusing symlink log file" >&2
      exit 2
    fi
    set +e
    (
      cd "$root"
      CGO_ENABLED=0 go test -count=1 -v -run 'TestCommit|TestManagerResumeJobRetriesBlockedCommit' ./internal/torrentstream/transfer/...
    ) >"$log_file" 2>&1
    rc=$?
    set -e
    cat "$log_file"
    metric="$(extract_metric "$log_file" "commit")"
    if [[ $rc -ne 0 || -z "$metric" ]]; then
      write_result "commit-protocol-fault-matrix" "FAIL" "${metric:-go test failed (rc=$rc)}" "overwrites=0,partial_publishes=0,scenarios>=6" 0 "commit test failed or missing metric"
      exit 1
    fi
    if ! python3 - "$metric" <<'PY'
import sys
kv = dict(part.split("=", 1) for part in sys.argv[1].split(",") if "=" in part)
ok = int(kv.get("overwrites", "1")) == 0 and int(kv.get("partial_publishes", "1")) == 0 and int(kv.get("scenarios", "0")) >= 6
raise SystemExit(0 if ok else 1)
PY
    then
      write_result "commit-protocol-fault-matrix" "FAIL" "$metric" "overwrites=0,partial_publishes=0,scenarios>=6" 0 "commit metric violated threshold"
      exit 1
    fi
    write_result "commit-protocol-fault-matrix" "PASS" "$metric" "overwrites=0,partial_publishes=0,scenarios>=6" 6
    ;;
  security|perf|package|all)
    write_result "$sub" "NOT_RUN" "not implemented yet" "see docs/rqbit-v2.md" 0 "gate subcommand scheduled for later PR"
    echo "error: rqbit-gate subcommand '$sub' is not implemented yet" >&2
    exit 2
    ;;
esac
