#!/usr/bin/env bash
# PR 差分からリスク区分（low / high）と理由を決定論的に判定するスクリプト。
# GitHub Actions の $GITHUB_OUTPUT や Cloud Build の env ファイルへそのまま流せる形式で出力する。
set -euo pipefail

BASE=${1:-origin/main}
TEST_PATHS=('tests/' '*_test.go' '*.test.*' '*.spec.*' '*.bats')
HIGH_RISK_RE='^(migrations/|scripts/|auth/|billing/|terraform/|k8s/|\.github/|cloudbuild/|AGENTS\.md$|SPEC\.md$|specs/.*SPEC\.md$|CODEOWNERS$|conftest\.py$|pyproject\.toml$|pytest\.ini$|go\.mod$|\.golangci\.yml$|package\.json$|tsconfig\.json$|(vitest|jest|playwright)\.config\.|Makefile$)'
DESTRUCTIVE_SQL_RE='(DROP[[:space:]]+(TABLE|COLUMN|INDEX|DATABASE)|TRUNCATE[[:space:]]+TABLE|ALTER[[:space:]]+TABLE.*DROP[[:space:]]+COLUMN)'

RISK="low"
REASONS=()

# 1. 高リスク領域・ハーネス・テスト基盤設定ファイルの変更を検知
if git diff --name-only "$BASE"...HEAD | grep -qE "$HIGH_RISK_RE"; then
  RISK="high"
  REASONS+=("protected_path")
fi

# 2. 既存テストの変更（M/R）は期待値書き換えリスクがあるため High Risk へ自動昇格（新規追加 A のみ Low 許可）
if git diff --name-status "$BASE"...HEAD -- "${TEST_PATHS[@]}" | grep -qE '^(M|R)'; then
  RISK="high"
  REASONS+=("existing_test_modified")
fi

# 3. 破壊的 SQL（DROP / TRUNCATE 等）の追加を検知
if git diff -U0 "$BASE"...HEAD -- 'migrations/' '*.sql' | grep -iqE "^\+.*${DESTRUCTIVE_SQL_RE}"; then
  RISK="high"
  REASONS+=("destructive_sql")
fi

echo "risk=${RISK}"
echo "reasons=${REASONS[*]:-none}"
