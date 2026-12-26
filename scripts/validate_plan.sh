#!/usr/bin/env bash
# PR 分割計画 JSON（plans/<KEY>.json）の機械検証スクリプト。
# 高リスクパス・テスト設定ファイルの漏れ、full/lite SPEC 整合、粒度、循環依存、並列 scope 重複を検査する。
set -euo pipefail

FILE=${1:-}
if [[ -z "$FILE" || ! -f "$FILE" ]]; then
  echo "ERROR: Usage: validate_plan.sh <plans/xxx.json>" >&2
  exit 1
fi

# 高リスク領域およびテスト基盤・設定ファイルの正規表現
HIGH_RISK_RE='^(migrations/|scripts/|auth/|billing/|terraform/|k8s/|\.github/|cloudbuild/|AGENTS\.md$|SPEC\.md$|specs/.*SPEC\.md$|CODEOWNERS$|conftest\.py$|pyproject\.toml$|pytest\.ini$|go\.mod$|\.golangci\.yml$|package\.json$|tsconfig\.json$|(vitest|jest|playwright)\.config\.|Makefile$)'

# 0. JSON 構文チェック
jq empty "$FILE" >/dev/null 2>&1 || { echo "ERROR: JSON 構文が不正です: $FILE" >&2; exit 1; }

# 1. 高リスクパスを含むタスクは risk=high かつ auto_merge=false を強制
jq -e --arg re "$HIGH_RISK_RE" '
  [.tasks[] | select(any(.scope[]; test($re)) and (.risk != "high" or .auto_merge != false))]
  | length == 0
' "$FILE" >/dev/null || {
  echo "ERROR: 高リスクパスまたはテスト設定ファイルを含むタスクは risk=high, auto_merge=false が必須です" >&2
  exit 1
}

# 2. risk=high タスクの auto_merge=true を禁止
jq -e '[.tasks[] | select(.risk == "high" and .auto_merge == true)] | length == 0' "$FILE" >/dev/null || {
  echo "ERROR: risk=high のタスクに auto_merge=true は設定できません" >&2
  exit 1
}

# 3. 必須項目・ID 一意性・粒度（1〜5 ファイル）・spec_level(full/lite)・可逆性方針・依存IDの存在を検査
jq -e '
  (.tasks | map(.id)) as $ids |
  (.tasks | length) >= 1 and
  ($ids | length) == ($ids | unique | length) and
  all(.tasks[];
    (.scope | length) >= 1 and (.scope | length) <= 5
    and ((.spec_level == "full" and ((.spec_path // "") | length) > 0)
      or (.spec_level == "lite" and ((.acceptance_criteria // []) | length) >= 1))
    and ((.verify_unit // "") | length) > 0
    and (.reversible_strategy | IN("git-revert", "feature-flag", "expand-only-migration"))
    and (.max_turns >= 1 and .max_turns <= 25)
    and all((.depends_on // [])[]; . as $d | $ids | index($d) != null)
  )
' "$FILE" >/dev/null || {
  echo "ERROR: 必須項目・spec_level(full/lite)・scope粒度(1〜5)・reversible_strategy・依存IDのいずれかが不正です" >&2
  exit 1
}

# 4. トポロジカル段階（並列実行グループ）を算出し、循環依存と同一段階内の scope 重複を検査
jq -e '
  def waves($rem; $done):
    if ($rem | length) == 0 then []
    else
      ($rem | map(select(all((.depends_on // [])[]; . as $d | $done | index($d) != null)))) as $ready |
      if ($ready | length) == 0 then error("CIRCULAR_DEPENDENCY")
      else [$ready] + waves($rem - $ready; $done + ($ready | map(.id))) end
    end;
  waves(.tasks; []) as $ws |
  all($ws[]; ([.[].scope[]] | length) == ([.[].scope[]] | unique | length))
' "$FILE" >/dev/null 2>&1 || {
  echo "ERROR: 循環依存または同一並列段階のタスク間で scope ファイルが重複しています" >&2
  exit 1
}

echo "PLAN OK: $FILE"
