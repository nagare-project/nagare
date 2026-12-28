#!/usr/bin/env python3
"""Aggregate rqbit-gate result.json records against scripts/qa/rqbit-cases.json.

Exit codes:
  0: all applicable P0/P1 cases PASS (P2 misses do not block release)
  1: at least one applicable P0/P1 case FAIL
  2: incomplete or invalid evidence (BLOCKED, NOT_RUN, missing case, zero samples, conflict)
"""

from __future__ import annotations

import argparse
import json
import os
import stat
import sys
import tempfile
from pathlib import Path
from typing import Any


VALID_STATUSES = {"PASS", "FAIL", "BLOCKED", "NOT_RUN", "N/A"}
MAX_RESULT_BYTES = 16 * 1024 * 1024


def read_regular_json(path: Path) -> Any:
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    fd = os.open(str(path), flags)
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise ValueError(f"not a regular file: {path}")
        if st.st_size > MAX_RESULT_BYTES:
            raise ValueError(f"result file too large ({st.st_size} bytes): {path}")
        with os.fdopen(fd, "r", encoding="utf-8") as f:
            fd = -1
            return json.load(f)
    finally:
        if fd >= 0:
            os.close(fd)


def load_cases(cases_path: Path) -> list[dict[str, Any]]:
    data = read_regular_json(cases_path)
    if not isinstance(data, dict):
        raise ValueError(f"cases manifest must be an object: {cases_path}")
    cases = data.get("cases")
    if not isinstance(cases, list) or not cases:
        raise ValueError(f"invalid or empty cases manifest: {cases_path}")
    for c in cases:
        if not isinstance(c, dict) or not isinstance(c.get("caseId"), str) or not c.get("priority"):
            raise ValueError(f"invalid case entry in {cases_path}")
    return cases


def load_records(results_dir: Path) -> list[dict[str, Any]]:
    records: list[dict[str, Any]] = []
    if not results_dir.exists():
        return records
    if results_dir.is_symlink():
        raise ValueError(f"refusing symlink results directory: {results_dir}")
    for path in sorted(results_dir.rglob("result.json")):
        if path.is_symlink():
            raise ValueError(f"refusing symlink result file: {path}")
        raw = read_regular_json(path)
        if isinstance(raw, list):
            for item in raw:
                if not isinstance(item, dict):
                    raise ValueError(f"non-object record inside list in {path}")
                item.setdefault("_source", str(path))
                records.append(item)
        elif isinstance(raw, dict):
            raw.setdefault("_source", str(path))
            records.append(raw)
        else:
            raise ValueError(f"invalid top-level JSON in {path}")
    return records


def parse_nonneg_int(val: Any) -> tuple[int, bool]:
    if isinstance(val, bool) or val is None:
        return 0, False
    if isinstance(val, int) and val >= 0:
        return val, True
    return 0, False


def record_samples(rec: dict[str, Any]) -> tuple[int, bool]:
    if "n" in rec and rec["n"] is not None:
        return parse_nonneg_int(rec["n"])
    if "samples" in rec and rec["samples"] is not None:
        return parse_nonneg_int(rec["samples"])
    return 0, False


def escape_md(text: str) -> str:
    return (
        str(text)
        .replace("&", "&amp;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
        .replace("|", "\\|")
        .replace("\r", " ")
        .replace("\n", " ")
    )


def aggregate(
    cases: list[dict[str, Any]],
    records: list[dict[str, Any]],
    platform: str | None = None,
    commit: str | None = None,
    engine: str | None = None,
) -> tuple[dict[str, Any], str, int]:
    by_case: dict[str, list[dict[str, Any]]] = {}
    for rec in records:
        cid = rec.get("caseId")
        if not isinstance(cid, str) or not cid:
            continue
        if engine and str(rec.get("engine", "")) != engine:
            continue
        if commit and str(rec.get("commit", "")) != commit:
            continue
        if platform:
            rec_plat = rec.get("platform")
            if not isinstance(rec_plat, str) or not rec_plat or rec_plat != platform:
                continue
        by_case.setdefault(cid, []).append(rec)

    rows: list[dict[str, Any]] = []
    has_fail = False
    has_blocked_or_missing = False
    p2_gaps: list[dict[str, Any]] = []

    for case in cases:
        cid = str(case["caseId"])
        priority = str(case["priority"]).upper()
        if priority not in ("P0", "P1", "P2"):
            has_blocked_or_missing = True
            rows.append(
                {
                    "caseId": cid,
                    "priority": priority,
                    "status": "BLOCKED",
                    "samples": 0,
                    "minSamples": 0,
                    "threshold": str(case.get("threshold", "")),
                    "reason": f"unknown priority {priority!r}",
                    "p2Miss": False,
                }
            )
            continue

        case_platforms = case.get("platforms") or []
        if platform and case_platforms and platform not in case_platforms:
            continue
        min_samples, min_ok = parse_nonneg_int(case.get("minSamples", 1))
        if not min_ok:
            min_samples = 1
        allow_na = bool(case.get("allowNA", False))
        recs = by_case.get(cid, [])

        p2_miss = False
        if not recs:
            status = "NOT_RUN"
            reason = "no result record found"
            samples = 0
        else:
            statuses = {str(r.get("status", "NOT_RUN")).upper() for r in recs}
            bad = statuses - VALID_STATUSES
            invalid_sample = False
            # Deduplicate repeated runs of the exact same (platform, scenario) by taking max sample count.
            sample_by_key: dict[tuple[str, str], int] = {}
            for r in recs:
                sval, ok = record_samples(r)
                if not ok:
                    invalid_sample = True
                key = (str(r.get("platform", "")), str(r.get("scenario", "")))
                if key not in sample_by_key or sval > sample_by_key[key]:
                    sample_by_key[key] = sval
                if str(r.get("p2Status", "")).upper() == "MISS" or r.get("excellentMet") is False:
                    p2_miss = True

            samples = sum(sample_by_key.values())
            reason = next((str(r.get("unrunReason")) for r in recs if r.get("unrunReason")), "")

            if bad:
                status = "BLOCKED"
                reason = f"invalid status values: {sorted(bad)}"
            elif invalid_sample:
                status = "BLOCKED"
                reason = "invalid sample count (must be non-negative integer)"
            elif len(statuses) > 1:
                status = "BLOCKED"
                reason = f"conflicting duplicate records: {sorted(statuses)}"
            else:
                status = next(iter(statuses))
                if status == "N/A" and not allow_na:
                    status = "BLOCKED"
                    reason = "N/A not permitted by case manifest"
                elif status == "PASS" and samples < min_samples:
                    status = "BLOCKED"
                    reason = f"insufficient samples: got {samples}, need {min_samples}"

        if p2_miss and status in ("PASS", "BLOCKED"):
            p2_gaps.append({"caseId": cid, "reason": "excellent target (P2) not met"})

        if priority in ("P0", "P1"):
            if status == "FAIL":
                has_fail = True
            elif status not in ("PASS", "N/A"):
                has_blocked_or_missing = True
        elif priority == "P2" and status != "PASS":
            p2_gaps.append({"caseId": cid, "reason": reason or f"status={status}"})

        rows.append(
            {
                "caseId": cid,
                "priority": priority,
                "status": status,
                "samples": samples,
                "minSamples": min_samples,
                "threshold": str(case.get("threshold", "")),
                "reason": reason,
                "p2Miss": p2_miss,
            }
        )

    if has_fail:
        verdict = "FAIL"
        exit_code = 1
    elif has_blocked_or_missing:
        verdict = "BLOCKED"
        exit_code = 2
    else:
        verdict = "PASS"
        exit_code = 0

    summary = {
        "verdict": verdict,
        "platform": platform or "all",
        "commit": commit or "any",
        "engine": engine or "any",
        "totalCases": len(rows),
        "passCount": sum(1 for r in rows if r["status"] == "PASS"),
        "failCount": sum(1 for r in rows if r["status"] == "FAIL"),
        "blockedCount": sum(1 for r in rows if r["status"] in ("BLOCKED", "NOT_RUN")),
        "p2Gaps": p2_gaps,
        "cases": rows,
    }

    lines = [
        "# nagare-rqbit Quality Gate Summary",
        "",
        f"- Verdict: **{verdict}**",
        f"- Platform: `{escape_md(summary['platform'])}`",
        f"- Commit: `{escape_md(summary['commit'])}`",
        f"- Counts: PASS={summary['passCount']}, FAIL={summary['failCount']}, BLOCKED/NOT_RUN={summary['blockedCount']}, Total={summary['totalCases']}",
        f"- P2 Gaps (non-blocking): {len(p2_gaps)}",
        "",
        "| Case | Priority | Status | Samples | Min | Notes |",
        "|---|---|---|---:|---:|---|",
    ]
    for r in rows:
        note = r["reason"] or ("P2 miss" if r["p2Miss"] else "")
        lines.append(
            f"| {escape_md(r['caseId'])} | {escape_md(r['priority'])} | {escape_md(r['status'])} | {r['samples']} | {r['minSamples']} | {escape_md(note)} |"
        )
    md = "\n".join(lines) + "\n"
    return summary, md, exit_code


def write_outputs(out_dir: Path, summary: dict[str, Any], md: str) -> None:
    if out_dir.is_symlink():
        raise SystemExit(f"refusing symlink output directory: {out_dir}")
    out_dir.mkdir(parents=True, exist_ok=True)
    for name, content in (
        ("quality-summary.json", json.dumps(summary, indent=2, ensure_ascii=False) + "\n"),
        ("quality-summary.md", md),
    ):
        target = out_dir / name
        if target.is_symlink():
            raise SystemExit(f"refusing to overwrite symlink: {target}")
        fd, tmp_name = tempfile.mkstemp(prefix=f".{name}.", dir=str(out_dir))
        try:
            os.chmod(tmp_name, 0o600)
            with os.fdopen(fd, "w", encoding="utf-8") as f:
                fd = -1
                f.write(content)
            os.replace(tmp_name, target)
        except Exception:
            if fd >= 0:
                os.close(fd)
            try:
                os.unlink(tmp_name)
            except OSError:
                pass
            raise


def main(argv: list[str] | None = None) -> int:
    try:
        ap = argparse.ArgumentParser()
        ap.add_argument("--cases", required=True)
        ap.add_argument("--results-dir", required=True)
        ap.add_argument("--out-dir", required=True)
        ap.add_argument("--platform", default=None)
        ap.add_argument("--commit", default=None)
        ap.add_argument("--engine", default=None)
        args = ap.parse_args(argv)

        cases = load_cases(Path(args.cases))
        records = load_records(Path(args.results_dir))
        summary, md, exit_code = aggregate(cases, records, args.platform, args.commit, args.engine)
        write_outputs(Path(args.out_dir), summary, md)
        print(f"verdict={summary['verdict']} exit={exit_code} summary={args.out_dir}/quality-summary.json")
        return exit_code
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
