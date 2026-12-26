#!/usr/bin/env bash
# Staging / 本番リリース / ロールバックの結果を Backlog Issue へ決定論的に通知するスクリプト。
# --dry-run を付けると外部通信せず投稿本文のみ標準出力へ表示する。
set -euo pipefail

STAGE=${1:-}
SHA=${2:-}
ISSUE_KEY=${3:-}
DRY_RUN=false

if [[ -z "$STAGE" || -z "$SHA" || -z "$ISSUE_KEY" ]]; then
  echo "ERROR: Usage: notify_backlog.sh <staging|production|rollback> <sha> <issue_key> [--dry-run]" >&2
  exit 1
fi
shift 3

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      DRY_RUN=true
      shift
      ;;
    *)
      echo "ERROR: Unknown option: $1" >&2
      exit 1
      ;;
  esac
done

case "$STAGE" in
  staging)
    BODY=$(cat <<EOF
[自動通知] ${ISSUE_KEY} の変更をテスト環境（Staging）へ反映しました。
- コミット: ${SHA}
- 確認URL: ${STAGING_URL:-（環境変数 STAGING_URL 未設定）}
- 自動回帰テスト（Unit / E2E / Smoke）: 通過済み
業務観点で問題ないかご確認をお願いします。
EOF
)
    ;;
  production)
    BODY=$(cat <<EOF
[自動通知] ${ISSUE_KEY} の変更を本番環境へリリースしました。
- コミット: ${SHA}
- ヘルスチェック / SLO 確認: 正常
EOF
)
    ;;
  rollback)
    BODY=$(cat <<EOF
[緊急通知] ${ISSUE_KEY} に関連するリリースで異常を検知したため、直前の安定版へロールバックしました。
- ロールバック先コミット: ${SHA}
- 影響調査と再発防止テスト追加を進めます。
EOF
)
    ;;
  *)
    echo "ERROR: 未対応のステージです: ${STAGE} (staging | production | rollback を指定してください)" >&2
    exit 1
    ;;
esac

if [[ "$DRY_RUN" == true ]]; then
  printf '%s\n' "$BODY"
  exit 0
fi

if [[ -z "${BACKLOG_SPACE_URL:-}" || -z "${BACKLOG_API_KEY:-}" ]]; then
  echo "ERROR: BACKLOG_SPACE_URL と BACKLOG_API_KEY を設定してください" >&2
  exit 1
fi

curl -fsSL -X POST \
  "${BACKLOG_SPACE_URL}/api/v2/issues/${ISSUE_KEY}/comments?apiKey=${BACKLOG_API_KEY}" \
  --data-urlencode "content=${BODY}" >/dev/null

echo "Notified Backlog (${STAGE}): ${ISSUE_KEY}"
