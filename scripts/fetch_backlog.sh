#!/usr/bin/env bash
# Backlog MCP が使えない環境向けの REST API 課題取得スクリプト。
# --from-fixtures <dir> を指定するとローカルの issue.json / comments.json からオフラインで intake.md を生成できる。
set -euo pipefail

ISSUE_KEY=${1:-}
if [[ -z "$ISSUE_KEY" ]]; then
  echo "ERROR: Usage: fetch_backlog.sh <ISSUE_KEY> [--from-fixtures <dir>]" >&2
  exit 1
fi
shift

FIXTURES_DIR=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --from-fixtures)
      FIXTURES_DIR=${2:-}
      shift 2
      ;;
    *)
      echo "ERROR: Unknown option: $1" >&2
      exit 1
      ;;
  esac
done

OUT_DIR="specs/${ISSUE_KEY}"

if [[ -n "$FIXTURES_DIR" ]]; then
  if [[ ! -f "${FIXTURES_DIR}/issue.json" || ! -f "${FIXTURES_DIR}/comments.json" ]]; then
    echo "ERROR: fixtures ディレクトリに issue.json / comments.json が見つかりません: ${FIXTURES_DIR}" >&2
    exit 1
  fi
  mkdir -p "$OUT_DIR"
  cp "${FIXTURES_DIR}/issue.json" "${OUT_DIR}/issue.json"
  cp "${FIXTURES_DIR}/comments.json" "${OUT_DIR}/comments.json"
else
  if [[ -z "${BACKLOG_SPACE_URL:-}" || -z "${BACKLOG_API_KEY:-}" ]]; then
    echo "ERROR: BACKLOG_SPACE_URL と BACKLOG_API_KEY を設定してください" >&2
    exit 1
  fi
  mkdir -p "$OUT_DIR"
  curl -fsSL "${BACKLOG_SPACE_URL}/api/v2/issues/${ISSUE_KEY}?apiKey=${BACKLOG_API_KEY}" \
    > "${OUT_DIR}/issue.json"
  curl -fsSL "${BACKLOG_SPACE_URL}/api/v2/issues/${ISSUE_KEY}/comments?apiKey=${BACKLOG_API_KEY}&count=50" \
    > "${OUT_DIR}/comments.json"
fi

# 課題本文とコメントを人間・AI が読みやすい Markdown へ整形
jq -r '"# \(.issueKey): \(.summary)\n\n## 起票内容\n\(.description // "")\n\n## コメント履歴"' \
  "${OUT_DIR}/issue.json" > "${OUT_DIR}/intake.md"
jq -r 'reverse | .[] | select(.content != null and (.content | length) > 0) | "- [\(.createdUser.name // "unknown")] \(.content)"' \
  "${OUT_DIR}/comments.json" >> "${OUT_DIR}/intake.md"

echo "Saved: ${OUT_DIR}/intake.md"
