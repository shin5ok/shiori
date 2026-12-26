#!/usr/bin/env python3
"""多言語テストレポート × SPEC.md ルールID 証跡照合スクリプト。

対応レポート形式（標準ライブラリのみで自動判別）:
- Go: go test -json の NDJSON
- TypeScript / JavaScript: Vitest / Jest JSON、Playwright JSON（flaky 分離対応）
- Python: pytest --junitxml の XML
- Bash: bats --formatter tap の TAP
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import xml.etree.ElementTree as ET
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

SPEC_ID_PATTERN = re.compile(r"\b([RIE])-(\d{2,})\b")


@dataclass
class TestRecord:
    """単一テストケースの正規化済み実行結果。"""

    name: str
    status: str  # "passed" | "failed" | "skipped"
    source: str
    flaky: bool = False


@dataclass
class EvidenceSummary:
    """複数レポートを統合した最終証跡サマリ。"""

    status: str
    totals: dict[str, int]
    spec_coverage: dict[str, dict[str, Any]]
    missing_spec_ids: list[str]
    flaky_tests: list[str]
    failed_tests: list[str]
    skipped_tests: list[str]
    records: list[dict[str, Any]] = field(default_factory=list)


def extract_spec_ids(spec_path: Path) -> list[str]:
    """SPEC.md からルールID（R-01, I-01, E-01 等）を出現順・重複なしで抽出する。"""
    text = spec_path.read_text(encoding="utf-8")
    seen: list[str] = []
    for prefix, num in SPEC_ID_PATTERN.findall(text):
        rule_id = f"{prefix}-{num}"
        if rule_id not in seen:
            seen.append(rule_id)
    return seen


def rule_matches_test_name(rule_id: str, test_name: str) -> bool:
    """R-01 に対し R-01 / R01 / R_01（Go の TestR01_... 等）を境界付きで照合する。"""
    prefix, num = rule_id.split("-", 1)
    pattern = re.compile(
        rf"(?<![A-Za-z0-9]){re.escape(prefix)}[-_]?{re.escape(num)}(?![0-9])",
        re.IGNORECASE,
    )
    # Go の pkg::TestR01_... のように先頭に Test がくっつく慣習も許容する
    go_pattern = re.compile(
        rf"(?:^|[./_:])test{re.escape(prefix)}[-_]?{re.escape(num)}(?![0-9])",
        re.IGNORECASE,
    )
    return bool(pattern.search(test_name) or go_pattern.search(test_name))


def parse_xml_report(path: Path) -> list[TestRecord]:
    """pytest --junitxml 等の XML テストレポートを解析する。"""
    tree = ET.parse(path)
    root = tree.getroot()
    records: list[TestRecord] = []
    for tc in root.iter("testcase"):
        name = tc.attrib.get("name", "")
        classname = tc.attrib.get("classname", "")
        full_name = f"{classname}::{name}" if classname else name
        if tc.find("failure") is not None or tc.find("error") is not None:
            status = "failed"
        elif tc.find("skipped") is not None:
            status = "skipped"
        else:
            status = "passed"
        records.append(TestRecord(name=full_name, status=status, source=path.name))
    return records


def parse_playwright_suites(
    suites: list[dict[str, Any]], source: str, prefix: str = ""
) -> list[TestRecord]:
    """Playwright JSON レポートのネストされた suites を再帰的に展開する。"""
    records: list[TestRecord] = []
    for suite in suites:
        title = suite.get("title", "")
        current_prefix = f"{prefix} > {title}" if prefix and title else (title or prefix)
        for spec in suite.get("specs", []):
            spec_title = spec.get("title", "")
            full_name = f"{current_prefix} :: {spec_title}" if current_prefix else spec_title
            for test in spec.get("tests", []):
                test_status = test.get("status", "")
                results = test.get("results", [])
                result_statuses = [r.get("status", "") for r in results]
                if test_status == "flaky" or (
                    "passed" in result_statuses
                    and any(s in ("failed", "timedOut") for s in result_statuses)
                ):
                    records.append(
                        TestRecord(name=full_name, status="passed", source=source, flaky=True)
                    )
                elif test_status in ("expected", "passed") or (
                    result_statuses and result_statuses[-1] == "passed"
                ):
                    records.append(TestRecord(name=full_name, status="passed", source=source))
                elif test_status == "skipped" or all(s == "skipped" for s in result_statuses):
                    records.append(TestRecord(name=full_name, status="skipped", source=source))
                else:
                    records.append(TestRecord(name=full_name, status="failed", source=source))
        if suite.get("suites"):
            records.extend(parse_playwright_suites(suite["suites"], source, current_prefix))
    return records


def parse_json_or_jsonl_report(path: Path, text: str) -> list[TestRecord]:
    """Go test -json (NDJSON) / Vitest・Jest JSON / Playwright JSON を自動判別して解析する。"""
    stripped = text.strip()
    if not stripped:
        return []

    # まず単一 JSON オブジェクト（Vitest / Jest / Playwright）として解釈を試みる
    try:
        payload = json.loads(stripped)
    except json.JSONDecodeError:
        payload = None

    if isinstance(payload, dict):
        # Vitest / Jest 形式
        if "testResults" in payload and isinstance(payload["testResults"], list):
            records: list[TestRecord] = []
            for suite in payload["testResults"]:
                for assertion in suite.get("assertionResults", []):
                    name = assertion.get("fullName") or assertion.get("title") or ""
                    raw_status = assertion.get("status", "")
                    if raw_status == "passed":
                        status = "passed"
                    elif raw_status in ("pending", "skipped", "todo", "disabled"):
                        status = "skipped"
                    else:
                        status = "failed"
                    records.append(TestRecord(name=name, status=status, source=path.name))
            return records

        # Playwright 形式
        if "suites" in payload and isinstance(payload["suites"], list):
            return parse_playwright_suites(payload["suites"], path.name)

    # NDJSON として解釈（Go の go test -json 出力）
    records = []
    for line in stripped.splitlines():
        line = line.strip()
        if not line:
            continue
        event = json.loads(line)
        if not isinstance(event, dict):
            continue
        test_name = event.get("Test")
        action = event.get("Action")
        if not test_name or action not in ("pass", "fail", "skip"):
            continue
        pkg = event.get("Package", "")
        full_name = f"{pkg}::{test_name}" if pkg else test_name
        status_map = {"pass": "passed", "fail": "failed", "skip": "skipped"}
        records.append(TestRecord(name=full_name, status=status_map[action], source=path.name))
    return records


def parse_tap_report(path: Path, text: str) -> list[TestRecord]:
    """Bats --formatter tap 等の TAP 形式レポートを解析する。"""
    records: list[TestRecord] = []
    tap_line = re.compile(r"^(ok|not ok)\s+\d+\s*(.*)$")
    for raw_line in text.splitlines():
        match = tap_line.match(raw_line.strip())
        if not match:
            continue
        outcome, desc = match.group(1), match.group(2).strip()
        if re.search(r"#\s*skip\b", desc, re.IGNORECASE):
            status = "skipped"
        elif outcome == "ok":
            status = "passed"
        else:
            status = "failed"
        records.append(TestRecord(name=desc, status=status, source=path.name))
    return records


def parse_report_file(path: Path) -> list[TestRecord]:
    """拡張子と先頭文字からレポート形式を自動判別して解析する。"""
    text = path.read_text(encoding="utf-8")
    stripped = text.lstrip()
    if path.suffix.lower() == ".xml" or stripped.startswith("<"):
        return parse_xml_report(path)
    if path.suffix.lower() in (".json", ".jsonl", ".ndjson") or stripped.startswith("{"):
        return parse_json_or_jsonl_report(path, text)
    if path.suffix.lower() == ".tap" or re.search(r"^(1\.\.\d+|ok \d+|not ok \d+)", stripped, re.M):
        return parse_tap_report(path, text)
    raise ValueError(f"未対応のテストレポート形式です: {path}")


def build_summary(records: list[TestRecord], spec_ids: list[str]) -> EvidenceSummary:
    """正規化済みテスト結果と SPEC ルール ID を突き合わせて最終サマリを構築する。"""
    passed_records = [r for r in records if r.status == "passed"]
    failed_tests = [r.name for r in records if r.status == "failed"]
    skipped_tests = [r.name for r in records if r.status == "skipped"]
    flaky_tests = [r.name for r in records if r.flaky]

    spec_coverage: dict[str, dict[str, Any]] = {}
    missing_spec_ids: list[str] = []
    for rid in spec_ids:
        matched = [r.name for r in passed_records if rule_matches_test_name(rid, r.name)]
        if matched:
            spec_coverage[rid] = {"status": "PASSED", "matched_tests": matched}
        else:
            spec_coverage[rid] = {"status": "MISSING", "matched_tests": []}
            missing_spec_ids.append(rid)

    is_pass = (
        len(records) > 0
        and len(failed_tests) == 0
        and len(skipped_tests) == 0
        and len(missing_spec_ids) == 0
    )

    return EvidenceSummary(
        status="PASS" if is_pass else "FAIL",
        totals={
            "total": len(records),
            "passed": len(passed_records),
            "failed": len(failed_tests),
            "skipped": len(skipped_tests),
            "flaky": len(flaky_tests),
        },
        spec_coverage=spec_coverage,
        missing_spec_ids=missing_spec_ids,
        flaky_tests=flaky_tests,
        failed_tests=failed_tests,
        skipped_tests=skipped_tests,
        records=[
            {"name": r.name, "status": r.status, "flaky": r.flaky, "source": r.source}
            for r in records
        ],
    )


def render_markdown(summary: EvidenceSummary) -> str:
    """PR コメント / Job Summary へそのまま貼れる Markdown 証跡表を生成する。"""
    lines = [
        f"## テスト証跡サマリ: **{summary.status}**",
        "",
        (
            f"- 実行: **{summary.totals['total']}** / "
            f"成功: **{summary.totals['passed']}** / "
            f"失敗: **{summary.totals['failed']}** / "
            f"スキップ: **{summary.totals['skipped']}** / "
            f"Flaky(リトライ通過): **{summary.totals['flaky']}**"
        ),
        "",
    ]

    if summary.spec_coverage:
        lines.extend(
            [
                "### SPEC ルールID × テスト結果",
                "",
                "| ルールID | 状態 | 対応テスト |",
                "|---|---|---|",
            ]
        )
        for rid, info in summary.spec_coverage.items():
            icon = "PASS" if info["status"] == "PASSED" else "MISSING"
            tests = ", ".join(f"`{t}`" for t in info["matched_tests"]) or "—"
            lines.append(f"| `{rid}` | **{icon}** | {tests} |")
        lines.append("")

    if summary.flaky_tests:
        lines.append("### Flaky 記録（リトライで通過）")
        for name in summary.flaky_tests:
            lines.append(f"- `{name}`")
        lines.append("")

    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="多言語テストレポートを統合し SPEC.md のルールID と照合する"
    )
    parser.add_argument("reports", nargs="+", type=Path, help="テストレポートファイル群")
    parser.add_argument("--spec", type=Path, default=None, help="照合対象の SPEC.md パス")
    parser.add_argument("--output-json", type=Path, default=None, help="JSON サマリ出力先")
    parser.add_argument("--output-md", type=Path, default=None, help="Markdown 証跡表出力先")
    args = parser.parse_args(argv)

    all_records: list[TestRecord] = []
    for report_path in args.reports:
        all_records.extend(parse_report_file(report_path))

    spec_ids = extract_spec_ids(args.spec) if args.spec else []
    summary = build_summary(all_records, spec_ids)
    markdown = render_markdown(summary)

    if args.output_json:
        args.output_json.parent.mkdir(parents=True, exist_ok=True)
        args.output_json.write_text(
            json.dumps(summary.__dict__, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )
    if args.output_md:
        args.output_md.parent.mkdir(parents=True, exist_ok=True)
        args.output_md.write_text(markdown + "\n", encoding="utf-8")

    print(markdown)
    return 0 if summary.status == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
