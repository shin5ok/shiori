#!/usr/bin/env bash
# 実装フェーズ（AGENT_PHASE=implement）中にテスト・テスト設定ファイルの編集を物理ブロックするフック。
# Claude Code 等の PreToolUse フックから標準入力でツール引数 JSON を受け取り、禁止対象なら exit 2 を返す。
set -euo pipefail

# 実装フェーズ以外（test_author や通常利用時）は素通りさせる
if [[ "${AGENT_PHASE:-}" != "implement" ]]; then
  exit 0
fi

INPUT=$(cat)
TARGET=$(printf '%s' "$INPUT" | jq -r '.tool_input.file_path // .tool_input.path // .file_path // .path // ""' 2>/dev/null || true)

if [[ -z "$TARGET" ]]; then
  exit 0
fi

# Python / Go / TS(JS) / Bats のテストファイルとテスト設定ファイルをブロック対象にする
BLOCK_RE='(^|/)(tests/|.*_test\.go$|.*\.test\.[^/]+$|.*\.spec\.[^/]+$|.*\.bats$|conftest\.py$|pyproject\.toml$|pytest\.ini$|(vitest|jest|playwright)\.config\.[^/]+$)'

if printf '%s' "$TARGET" | grep -qE "$BLOCK_RE"; then
  echo "BLOCKED: 実装フェーズではテストおよびテスト設定ファイル（${TARGET}）を編集できません。テストや仕様の誤りを見つけた場合は編集せず BLOCKED.md に理由を書いて停止してください。" >&2
  exit 2
fi

exit 0
