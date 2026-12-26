#!/usr/bin/env bash
# テスト改ざん（削除・skip/.only 追加・アサーション削減）を機械検知するガードスクリプト。
# Python / Go / TypeScript(JavaScript) / Bash(Bats) の各テスト形式に対応する。
set -euo pipefail

BASE=${1:-origin/main}
TEST_PATHS=('tests/' '*_test.go' '*.test.*' '*.spec.*' '*.bats')

# 1. 既存テストファイルの削除を禁止
if git diff --name-status "$BASE"...HEAD -- "${TEST_PATHS[@]}" | grep -q '^D'; then
  echo "ERROR: 既存テストファイルの削除を検出しました" >&2
  exit 1
fi

# 2. skip / xfail / .only などのテスト無効化・限定実行の新規追加を禁止
SKIP_RE='(pytest\.mark\.(skip|xfail)|unittest\.skip|t\.Skip(f|Now)?\(|(test|it|describe)\.(skip|only))'
if git diff -U0 "$BASE"...HEAD -- "${TEST_PATHS[@]}" | grep -qE "^\+.*${SKIP_RE}"; then
  echo "ERROR: テストのスキップまたは限定実行(.only)の追加を検出しました" >&2
  exit 1
fi

# 2b. Bats ファイル専用の skip 行追加を禁止
if git diff -U0 "$BASE"...HEAD -- '*.bats' | grep -qE '^\+[[:space:]]*skip([[:space:]]|$)'; then
  echo "ERROR: Bats テストでの skip 追加を検出しました" >&2
  exit 1
fi

# 3. テスト内のアサーション数が純減（テスト弱体化）していないか検査
ASSERT_RE='\b(assert|assert_[a-z_]+|expect\(|t\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(|require\.[A-Za-z]+)'
REMOVED=$(git diff -U0 "$BASE"...HEAD -- "${TEST_PATHS[@]}" | grep -cE "^-.*${ASSERT_RE}" || true)
ADDED=$(git diff -U0 "$BASE"...HEAD -- "${TEST_PATHS[@]}" | grep -cE "^\+.*${ASSERT_RE}" || true)
if [ "$REMOVED" -gt "$ADDED" ]; then
  echo "ERROR: テストのアサーション数が純減しています (removed=${REMOVED} > added=${ADDED})" >&2
  exit 1
fi

echo "TEST INTEGRITY OK"
