#!/usr/bin/env bash
# HITL ②（最後の E2E レビュー）向けに、plans/*.json・SPEC.md・テスト証跡（verify-report.json）を統合し、
# 人間が具体的に確認できるわかりやすい E2E レビューシート（Markdown）を自動生成するスクリプト。
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

PLAN=""
STAGING_URL=""
OUTPUT=""

usage() {
  cat <<EOF
Usage: $(basename "$0") <plans/xxx.json> [OPTIONS]

Generate a concrete, human-friendly E2E review sheet (Markdown) combining:
- Task/PR status and rollback instructions
- Plain-Japanese SPEC rule descriptions x automated test results
- Automated E2E test results
- Step-by-step manual E2E review checklist extracted from SPEC.md (5.2)

Options:
  --staging-url URL   Staging or local preview URL to include in the review sheet
  --output FILE       Output Markdown path (default: artifacts/<REQ_ID>/e2e-review.md)
  -h, --help          Show this help
EOF
}

POSITIONAL=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --staging-url) STAGING_URL=${2:?ERROR: --staging-url requires a value}; shift 2 ;;
    --output) OUTPUT=${2:?ERROR: --output requires a value}; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "ERROR: Unknown option: $1" >&2; exit 1 ;;
    *) POSITIONAL+=("$1"); shift ;;
  esac
done

PLAN=${POSITIONAL[0]:-}
if [[ -z "$PLAN" || ! -f "$PLAN" ]]; then
  echo "ERROR: Usage: $(basename "$0") <plans/xxx.json> [--staging-url URL] [--output FILE]" >&2
  exit 1
fi

KEY=$(jq -r '.req_id // .backlog_key // empty' "$PLAN")
if [[ -z "$KEY" ]]; then
  echo "ERROR: plans JSON に req_id または backlog_key が必要です: $PLAN" >&2
  exit 1
fi

[[ -n "$OUTPUT" ]] || OUTPUT="artifacts/${KEY}/e2e-review.md"
mkdir -p "$(dirname "$OUTPUT")"

BASE_BRANCH=$(jq -r '.base_branch // "main"' "$PLAN")

# マージ済みコミット履歴と PR 一覧を取得（取得不可時は空で継続）
MERGED_LOG=$(git log --format=%s "origin/${BASE_BRANCH}" 2>/dev/null || git log --format=%s -n 50 2>/dev/null || true)
MERGED_PRS=""
if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
  MERGED_PRS=$(gh pr list --state merged --limit 200 --json headRefName --jq '.[].headRefName' 2>/dev/null || true)
fi

python3 - "$PLAN" "$OUTPUT" "$STAGING_URL" "$MERGED_LOG" "$MERGED_PRS" <<'PY'
import json
import re
import sys
from pathlib import Path

plan_path = Path(sys.argv[1])
out_path = Path(sys.argv[2])
staging_url = sys.argv[3].strip()
merged_log = sys.argv[4]
merged_prs = {line.strip().lower() for line in sys.argv[5].splitlines() if line.strip()}

plan = json.loads(plan_path.read_text(encoding="utf-8"))
req_id = plan.get("req_id") or plan.get("backlog_key") or "REQ"
source = plan.get("source") or {}
source_label = (
    f"{source.get('type', 'backlog')}: `{source.get('ref', req_id)}`"
    if source
    else f"backlog: `{req_id}`"
)

REVERSIBLE_LABELS = {
    "feature-flag": "Feature Flag を OFF に戻して即時停止",
    "expand-only-migration": "互換追加のみのためアプリ切戻しで復旧（DB 破壊なし）",
    "git-revert": "該当 PR を `git revert` して即時復旧",
}


def parse_spec_descriptions(spec_path: Path) -> dict[str, str]:
    """SPEC.md から [R-01] / [I-01] / [E-01] のやさしい説明文を抽出する。"""
    desc_map: dict[str, str] = {}
    if not spec_path.is_file():
        return desc_map
    text = spec_path.read_text(encoding="utf-8")
    # テーブル形式: | `[R-01]` | 種別 | 確認すること | ... |
    table_re = re.compile(
        r"^\|\s*`?\[?([RIE]-\d{2,})\]?`?\s*\|\s*[^|]*\|\s*([^|]+)\|",
        re.M,
    )
    for rid, desc in table_re.findall(text):
        cleaned = desc.strip()
        if cleaned and not cleaned.startswith("[例:"):
            desc_map.setdefault(rid, cleaned)

    # 箇条書き形式: - [R-01] 説明文
    bullet_re = re.compile(r"^\s*[-*]\s*`?\[?([RIE]-\d{2,})\]?`?[:：]?\s*(.+)$", re.M)
    for rid, desc in bullet_re.findall(text):
        cleaned = desc.strip()
        if cleaned and rid not in desc_map:
            desc_map[rid] = cleaned
    return desc_map


def parse_e2e_scenarios(spec_path: Path, task_id: str) -> list[dict[str, str]]:
    """SPEC.md の E2E 確認シナリオ表（E2E-01 等）を抽出する。"""
    scenarios: list[dict[str, str]] = []
    if not spec_path.is_file():
        return scenarios
    text = spec_path.read_text(encoding="utf-8")
    for line in text.splitlines():
        if not line.strip().startswith("|"):
            continue
        cols = [c.strip() for c in line.strip().strip("|").split("|")]
        if len(cols) >= 5 and re.match(r"^`?E2E-\d+`?$", cols[0], re.I):
            sid = cols[0].strip("`")
            goal = cols[1]
            if goal.startswith("[例:"):
                continue
            scenarios.append(
                {
                    "task_id": task_id,
                    "id": sid,
                    "goal": goal,
                    "prep": cols[2],
                    "steps": cols[3],
                    "expected": cols[4],
                    "auto": cols[5] if len(cols) >= 6 else "目視",
                }
            )
    return scenarios


def read_risk(req_key: str, task_id: str, default_risk: str) -> tuple[str, str]:
    risk_file = Path("artifacts") / f"{req_key}-{task_id}" / "risk.env"
    if not risk_file.is_file():
        return default_risk, "—"
    risk, reasons = default_risk, "none"
    for line in risk_file.read_text(encoding="utf-8").splitlines():
        if line.startswith("risk="):
            risk = line.split("=", 1)[1].strip()
        elif line.startswith("reasons="):
            reasons = line.split("=", 1)[1].strip()
    return risk, reasons


def read_report(req_key: str, task_id: str) -> dict | None:
    report_file = Path("artifacts") / f"{req_key}-{task_id}" / "verify-report.json"
    if not report_file.is_file():
        return None
    try:
        return json.loads(report_file.read_text(encoding="utf-8"))
    except Exception:
        return None


totals = {"total": 0, "passed": 0, "failed": 0, "skipped": 0, "flaky": 0}
task_rows: list[str] = []
spec_rows: list[str] = []
auto_e2e_rows: list[str] = []
manual_scenarios: list[dict[str, str]] = []
merged_count = 0
high_risk_waiting: list[str] = []

for task in plan.get("tasks", []):
    tid = task["id"]
    title = task.get("title", tid)
    spec_path_str = task.get("spec_path") or ""
    spec_path = Path(spec_path_str) if spec_path_str else Path("")
    risk, reasons = read_risk(req_id, tid, task.get("risk", "low"))
    reversible = task.get("reversible_strategy", "git-revert")
    rev_text = REVERSIBLE_LABELS.get(reversible, reversible)

    branch_pat = f"feat/{req_id.lower()}-{tid.lower()}"
    is_merged = (f"({req_id}-{tid})".lower() in merged_log.lower()) or (branch_pat in merged_prs)
    if is_merged:
        merged_count += 1
        state_label = "マージ済み"
    elif risk == "high":
        high_risk_waiting.append(tid)
        state_label = "要承認（High Risk）"
    else:
        state_label = "検証済み / 進行中"

    report = read_report(req_id, tid)
    if report:
        t = report.get("totals", {})
        for k in totals:
            totals[k] += int(t.get(k, 0))
        test_label = (
            f"**{report.get('status', 'UNKNOWN')}** "
            f"({t.get('passed', 0)}/{t.get('total', 0)} 合格"
            + (f", Flaky {t.get('flaky', 0)}" if t.get("flaky", 0) else "")
            + ")"
        )
    else:
        test_label = "レポート未生成"

    risk_badge = "Low（自動マージ対象）" if risk == "low" else f"**High（要承認: `{reasons}`）**"
    task_rows.append(
        f"| `{tid}` | {title} | {risk_badge} | {state_label} | {test_label} | {rev_text} |"
    )

    desc_map = parse_spec_descriptions(spec_path) if spec_path_str else {}
    if report and report.get("spec_coverage"):
        for rid, info in report["spec_coverage"].items():
            st = "合格" if info.get("status") == "PASSED" else "**未カバー**"
            desc = desc_map.get(rid, "（SPEC.md 参照）")
            matched = ", ".join(f"`{m}`" for m in info.get("matched_tests", [])) or "—"
            spec_rows.append(f"| `{tid}` | `{rid}` | {desc} | {st} | {matched} |")

    if report:
        for rec in report.get("records", []):
            src = (rec.get("source") or "").lower()
            name = rec.get("name") or ""
            if "playwright" in src or "e2e" in src or "e2e" in name.lower():
                if rec.get("flaky"):
                    icon = "リトライ合格（Flaky）"
                elif rec.get("status") == "passed":
                    icon = "合格"
                elif rec.get("status") == "skipped":
                    icon = "スキップ"
                else:
                    icon = "**失敗**"
                auto_e2e_rows.append(f"| `{tid}` | `{name}` | {icon} | `{rec.get('source', '')}` |")

    extracted = parse_e2e_scenarios(spec_path, tid) if spec_path_str else []
    if extracted:
        manual_scenarios.extend(extracted)
    else:
        # E2E シナリオ表が未記載のタスクは acceptance_criteria / SPEC ルールから確認項目のたたき台を補完
        for idx, crit in enumerate(task.get("acceptance_criteria") or [], start=1):
            manual_scenarios.append(
                {
                    "task_id": tid,
                    "id": f"{tid}-CHK-{idx:02d}",
                    "goal": crit,
                    "prep": "対象環境を開く",
                    "steps": f"`{title}` の変更箇所を操作・確認する",
                    "expected": crit,
                    "auto": "目視",
                }
            )

total_tasks = len(plan.get("tasks", []))
lines = [
    f"# 最終 E2E レビューシート（{req_id}）",
    "",
    "人間が最後に確認するためのまとめシートです。上から順に確認し、問題なければリリース承認へ進みます。",
    "",
    "## 1. 全体サマリ（ひと目でわかる結果）",
    "",
    f"- **要件**: `{req_id}`（{source_label}）",
    f"- **確認先 URL**: {staging_url if staging_url else '（ローカル起動 URL または Staging URL を記入）'}",
    f"- **PR 進捗**: 完了（マージ済み） **{merged_count} / {total_tasks}** 件"
    + (f"（High Risk 承認待ち: {', '.join(f'`{x}`' for x in high_risk_waiting)}）" if high_risk_waiting else "（承認待ちなし）"),
    (
        f"- **自動テスト合計**: 実行 **{totals['total']}** 件 / "
        f"合格 **{totals['passed']}** 件 / "
        f"失敗 **{totals['failed']}** 件 / "
        f"スキップ **{totals['skipped']}** 件 / "
        f"Flaky **{totals['flaky']}** 件"
    ),
    "",
    "## 2. 今回の変更一覧と万が一の戻し方",
    "",
    "| タスク | できるようになったこと（PR） | リスク区分 | 状態 | 自動テスト | 万が一の戻し方 |",
    "|---|---|---|---|---|---|",
    *task_rows,
    "",
]

if spec_rows:
    lines.extend(
        [
            "## 3. SPEC ルールごとの自動テスト合格状況",
            "",
            "| タスク | ルールID | 仕様の内容（確認したこと） | 結果 | 根拠テスト |",
            "|---|---|---|---|---|",
            *spec_rows,
            "",
        ]
    )

if auto_e2e_rows:
    lines.extend(
        [
            "## 4. 自動 E2E テストの実行結果",
            "",
            "| タスク | シナリオ | 結果 | レポート |",
            "|---|---|---|---|",
            *auto_e2e_rows,
            "",
        ]
    )

lines.extend(
    [
        "## 5. 目視 E2E レビュー確認手順（3 分チェックリスト）",
        "",
    ]
)

if manual_scenarios:
    for sc in manual_scenarios:
        lines.extend(
            [
                f"- [ ] **{sc['id']}（{sc['task_id']}）: {sc['goal']}**（区分: {sc['auto']}）",
                f"  - **事前準備**: {sc['prep']}",
                f"  - **操作手順**: {sc['steps']}",
                f"  - **期待する画面・結果**: {sc['expected']}",
            ]
        )
else:
    lines.append("- [ ] 確認先 URL を開き、主要な正常系フローとエラー時の案内メッセージが仕様どおりに表示されることを確認する")

lines.extend(
    [
        "",
        "## 6. 最終判断（HITL ②）",
        "",
        "- [ ] 上記の目視 E2E チェックリストがすべて期待どおりに動作した",
        "- [ ] 画面文言・エラー案内がエンドユーザーにとってわかりやすい",
        "- [ ] 万が一の戻し方（セクション 2）を確認した",
        "",
        "> 問題なければ **本番リリース承認（必須③）** へ進めます。違和感や不具合があれば、そのまま `incident-to-regression` スキルで再現テストを追加して修正ループへ戻せます。",
        "",
    ]
)

out_path.write_text("\n".join(lines), encoding="utf-8")
print(f"E2E REVIEW READY: {out_path}")
PY
