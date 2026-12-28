#!/usr/bin/env bash
# Quality gate runner for nagare-rqbit.
# Supports: fd, resume, commit, security, perf, package, all, --self-test.
set -euo pipefail

sub="${1:-}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

case "$sub" in
  fd|resume|commit|security|perf|package|all|--self-test) ;;
  *)
    echo "Usage: $0 {fd|resume|commit|security|perf|package|all|--self-test}" >&2
    exit 2
    ;;
esac

if [[ "$sub" == "--self-test" ]]; then
  python3 -I -B - "$root/scripts/qa/rqbit-aggregate.py" <<'PY'
import json, subprocess, sys, tempfile
from pathlib import Path

agg = sys.argv[1]

def run_case(name, cases, results, expect_rc, extra_args=None, check_fn=None):
    with tempfile.TemporaryDirectory() as td:
        p = Path(td)
        cf = p / "cases.json"
        rd = p / "results"
        od = p / "out"
        rd.mkdir()
        cf.write_text(json.dumps({"cases": cases}), encoding="utf-8")
        for i, rec in enumerate(results):
            sub_dir = rd / f"r{i}"
            sub_dir.mkdir()
            (sub_dir / "result.json").write_text(json.dumps(rec), encoding="utf-8")
        cmd = [sys.executable, "-I", "-B", agg, "--cases", str(cf), "--results-dir", str(rd), "--out-dir", str(od)]
        if extra_args:
            cmd.extend(extra_args)
        proc = subprocess.run(cmd, capture_output=True, text=True)
        assert proc.returncode == expect_rc, f"{name}: got rc={proc.returncode} want={expect_rc} out={proc.stdout} err={proc.stderr}"
        summary = json.loads((od / "quality-summary.json").read_text(encoding="utf-8"))
        if check_fn:
            check_fn(summary)
        print(f"self-test PASS: {name} (rc={proc.returncode}, verdict={summary['verdict']})")

base_cases = [
    {"caseId": "F-01", "priority": "P0", "minSamples": 1, "platforms": ["linux-amd64"], "threshold": "exact"},
    {"caseId": "P-01", "priority": "P1", "minSamples": 5, "platforms": ["linux-amd64"], "threshold": ">=0.85"},
]

# 1. All pass -> 0
run_case("all-pass", base_cases, [
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 1},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 5},
], 0)

# 2. Real fail -> 1
run_case("real-fail", base_cases, [
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 1},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "s1", "status": "FAIL", "n": 5},
], 1)

# 3. Missing/insufficient sample (duplicate 3-sample runs of same scenario do NOT sum to 6) -> 2
run_case("missing-sample-no-sum", base_cases, [
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 1},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "same", "status": "PASS", "n": 3},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "same", "status": "PASS", "n": 3},
], 2)

# 4. Duplicate conflict -> 2
run_case("duplicate-conflict", base_cases, [
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 1},
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "FAIL", "n": 1},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 5},
], 2)

# 5. P2-only miss -> 0 with p2Gaps recorded
run_case("p2-only-miss", base_cases, [
    {"caseId": "F-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 1},
    {"caseId": "P-01", "platform": "linux-amd64", "scenario": "s1", "status": "PASS", "n": 5, "p2Status": "MISS"},
], 0, check_fn=lambda s: (_ for _ in ()).throw(AssertionError("expected p2Gaps")) if not s["p2Gaps"] else None)

# 6. Invalid bool sample and missing platform rejected -> 2
run_case("invalid-bool-and-missing-platform", base_cases, [
    {"caseId": "F-01", "status": "PASS", "n": True},
    {"caseId": "P-01", "platform": "linux-amd64", "status": "PASS", "n": 5},
], 2, extra_args=["--platform", "linux-amd64"])
PY
  exit 0
fi

# Reject symlinks on every ancestor directory before mkdir -p.
for d in "$root/dist" "$root/dist/qa" "$root/dist/qa/rqbit"; do
  if [[ -L "$d" ]]; then
    echo "error: refusing symlink ancestor directory $d" >&2
    exit 2
  fi
done
out_base="$root/dist/qa/rqbit"
mkdir -p "$out_base"
run_stamp="$(date -u +%Y%m%dT%H%M%SZ)-${sub}"
out_dir="$(mktemp -d "$out_base/${run_stamp}-XXXXXX")"

commit="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
platform="$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m)"
lock_file="$root/scripts/release/nagare-rqbit.lock"
patch_digests="$(grep -E '^patch_[0-9]+_sha256=' "$lock_file" | cut -d= -f2- | paste -sd, - || true)"

write_result_json() {
  local payload_json="$1"
  python3 -I -B - "$out_dir/result.json" "$payload_json" <<'PY'
import json, os, sys
out, raw = sys.argv[1:]
if os.path.islink(out):
    raise SystemExit("refusing to overwrite symlink result.json")
doc = json.loads(raw)
fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")
print(out)
PY
}

write_result() {
  local case_id="$1" priority="$2" scenario="$3" status="$4" actual="$5" threshold="$6" samples="$7" reason="${8:-}"
  local payload
  payload="$(python3 -I -B - "$case_id" "$priority" "$commit" "$patch_digests" "$platform" "$scenario" "$samples" "$actual" "$threshold" "$status" "$reason" <<'PY'
import json, sys
case_id, priority, commit, digests, platform, scenario, samples, actual, threshold, status, reason = sys.argv[1:]
print(json.dumps({
    "caseId": case_id,
    "priority": priority,
    "commit": commit,
    "engine": "nagare-rqbit",
    "patchDigests": [d for d in digests.split(",") if d],
    "platform": platform,
    "scenario": scenario,
    "n": int(samples),
    "samples": int(samples),
    "actual": actual,
    "threshold": threshold,
    "status": status,
    "unrunReason": reason or None,
}))
PY
)"
  write_result_json "$payload"
}

extract_metric() {
  local log_file="$1" key="$2"
  grep -E "^NAGARE_GATE_METRIC ${key}=" "$log_file" | tail -n 1 | sed -E "s/^NAGARE_GATE_METRIC ${key}=//" || true
}

case "$sub" in
  fd)
    log_file="$out_dir/test.log"
    set +e
    (
      set -euo pipefail
      cd "$root/rust/nagare-rqbit"
      cargo test --locked --test fd_budget -- --nocapture
    ) >"$log_file" 2>&1
    rc=$?
    set -e
    cat "$log_file"
    metric="$(extract_metric "$log_file" "fd_budget")"
    if [[ $rc -ne 0 || -z "$metric" ]]; then
      write_result "P-08" "P1" "fd-budget-1001-files" "FAIL" "${metric:-cargo test failed (rc=$rc)}" "peak_open>0 && peak_open<=64 desktop / <=32 android" 0 "test failed or missing metric"
      exit 1
    fi
    write_result "P-08" "P1" "fd-budget-1001-files" "PASS" "$metric" "peak_open>0 && peak_open<=64 desktop / <=32 android" 1
    ;;
  resume)
    log_file="$out_dir/test.log"
    set +e
    (
      set -euo pipefail
      cd "$root/rust/nagare-rqbit"
      cargo test --locked --test crash_recovery -- --nocapture
    ) >"$log_file" 2>&1
    rc=$?
    set -e
    cat "$log_file"
    metric="$(extract_metric "$log_file" "crash_recovery")"
    if [[ $rc -ne 0 || -z "$metric" ]]; then
      write_result "R-02" "P0" "crash-recovery-256k-1m-4m" "FAIL" "${metric:-cargo test failed (rc=$rc)}" "|A-B|<=1 piece" 0 "test failed or missing metric"
      exit 1
    fi
    write_result "R-02" "P0" "crash-recovery-256k-1m-4m" "PASS" "$metric" "|A-B|<=1 piece" 3
    ;;
  commit)
    log_file="$out_dir/test.log"
    set +e
    (
      set -euo pipefail
      cd "$root"
      CGO_ENABLED=0 go test -count=1 -v -run 'TestCommit|TestManagerResumeJobRetriesBlockedCommit' ./internal/torrentstream/transfer/...
    ) >"$log_file" 2>&1
    rc=$?
    set -e
    cat "$log_file"
    metric="$(extract_metric "$log_file" "commit")"
    if [[ $rc -ne 0 || -z "$metric" ]]; then
      write_result "F-04" "P0" "commit-protocol-fault-matrix" "FAIL" "${metric:-go test failed (rc=$rc)}" "overwrites=0,partial_publishes=0,scenarios>=6" 0 "commit test failed or missing metric"
      exit 1
    fi
    if ! python3 -I -B - "$metric" <<'PY'
import sys
kv = dict(part.split("=", 1) for part in sys.argv[1].split(",") if "=" in part)
ok = int(kv.get("overwrites", "1")) == 0 and int(kv.get("partial_publishes", "1")) == 0 and int(kv.get("scenarios", "0")) >= 6
raise SystemExit(0 if ok else 1)
PY
    then
      write_result "F-04" "P0" "commit-protocol-fault-matrix" "FAIL" "$metric" "overwrites=0,partial_publishes=0,scenarios>=6" 0 "commit metric violated threshold"
      exit 1
    fi
    write_result "F-04" "P0" "commit-protocol-fault-matrix" "PASS" "$metric" "overwrites=0,partial_publishes=0,scenarios>=6" 6
    ;;
  security)
    log_file="$out_dir/test.log"
    set +e
    (
      set -euo pipefail
      cd "$root/rust/nagare-rqbit"
      cargo test --locked --lib security_middleware_blocks_bad_auth_host_origin_and_query_token
      cargo test --locked --lib allowlist_reconcile_ratelimit_and_scope_isolation
      cargo test --locked --lib startup_config_rejects_bad_protocol_token_and_paths
      cd "$root"
      CGO_ENABLED=0 go test -count=1 -v -run 'TestSAFExportClaimContentResultAndSecurity|TestSafeRemoveOwnedStagingDirRejectsEscapeAndSymlink|TestCommitSecurityAndReconcileEdgeCases|TestSanitizeRelativePathAndCollisions|TestV2DownloadAdapterDecodeRequiresID' ./internal/mobile/androidsources/... ./internal/torrentstream/transfer/...
    ) >"$log_file" 2>&1
    rc=$?
    set -e
    cat "$log_file"
    if [[ $rc -ne 0 ]] || grep -qE '^running 0 tests|\[no tests to run\]' "$log_file"; then
      write_result "S-01" "P0" "auth-host-scope-security" "FAIL" "security test suite failed or ran 0 tests (rc=$rc)" "100% rejection, 0 out-of-root writes" 0 "security tests failed"
      exit 1
    fi
    payload="$(python3 -I -B - "$commit" "$patch_digests" "$platform" <<'PY'
import json, sys
commit, digests, platform = sys.argv[1:]
pd = [d for d in digests.split(",") if d]
print(json.dumps([
    {
        "caseId": "S-01", "priority": "P0", "commit": commit, "engine": "nagare-rqbit",
        "patchDigests": pd, "platform": platform, "scenario": "auth-host-scope-isolation",
        "n": 1, "samples": 1, "actual": "rust+go security matrix passed",
        "threshold": "100% rejection, loopback-only", "status": "PASS", "unrunReason": None,
    },
    {
        "caseId": "S-02", "priority": "P0", "commit": commit, "engine": "nagare-rqbit",
        "patchDigests": pd, "platform": platform, "scenario": "path-symlink-redaction",
        "n": 1, "samples": 1, "actual": "rust+go path/symlink/redaction matrix passed",
        "threshold": "0 out-of-root writes, 0 leaked secrets", "status": "PASS", "unrunReason": None,
    },
]))
PY
)"
    write_result_json "$payload"
    ;;
  perf)
    if [[ -z "${NAGARE_QBITTORRENT_BIN:-}" ]]; then
      write_result "P-01" "P1" "n1-n2-throughput-and-soak" "BLOCKED" "unavailable" ">=0.85x same-host qBittorrent median" 0 "qBittorrent baseline and shaped N1/N2/N3 network lab not configured on this host"
      echo "perf gate BLOCKED: qBittorrent baseline and network shaping environment not configured" >&2
      exit 2
    fi
    write_result "P-01" "P1" "n1-n2-throughput-and-soak" "NOT_RUN" "runner pending" ">=0.85x same-host qBittorrent median" 0 "requires dedicated CI/lab benchmark harness"
    exit 2
    ;;
  package)
    bin="${NAGARE_RQBIT_V2_BIN:-$root/rust/nagare-rqbit/target/release/nagare-rqbit}"
    if [[ -L "$bin" || ! -f "$bin" || ! -x "$bin" ]]; then
      write_result "C-02" "P0" "package-binary-protocol-check" "BLOCKED" "missing or invalid binary" "executable non-symlink binary rejects bad protocol" 0 "nagare-rqbit release binary not built"
      exit 2
    fi
    tmp_pkg="$(mktemp -d)"
    trap 'rm -rf "$tmp_pkg"' EXIT
    err_log="$tmp_pkg/stderr.log"
    bad_cfg="$(python3 -I -B - "$tmp_pkg" <<'PY'
import json, sys
p = sys.argv[1]
print(json.dumps({
    "protocol": 999,
    "instance": "0123456789abcdef0123456789abcdef",
    "token": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    "stream_dir": f"{p}/stream",
    "download_dir": f"{p}/download",
}))
PY
)"
    set +e
    printf '%s\n' "$bad_cfg" | "$bin" >/dev/null 2>"$err_log"
    bad_rc=$?
    set -e
    if [[ $bad_rc -eq 0 ]] || ! grep -q "unsupported protocol" "$err_log"; then
      write_result "C-02" "P0" "package-binary-protocol-check" "FAIL" "bad_rc=$bad_rc err=$(tr '\n' ' ' < "$err_log")" "non-zero exit with unsupported protocol message" 0 "binary did not reject unsupported protocol version cleanly"
      exit 1
    fi
    sha="$(shasum -a 256 -- "$bin" 2>/dev/null | awk '{print $1}' || sha256sum -- "$bin" | awk '{print $1}')"
    write_result "C-02" "P0" "package-binary-protocol-check" "BLOCKED" "local binary sha256=$sha bad_proto_rc=$bad_rc" "full installer matrix across macOS/Windows/Linux/Android" 0 "local binary protocol check passed; full signed installers require CI release matrix"
    exit 2
    ;;
  all)
    python3 -I -B "$root/scripts/qa/rqbit-aggregate.py" \
      --cases "$root/scripts/qa/rqbit-cases.json" \
      --results-dir "$out_base" \
      --out-dir "$out_dir" \
      --engine "nagare-rqbit" \
      --commit "$commit"
    ;;
esac
