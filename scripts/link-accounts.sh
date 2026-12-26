#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
if [[ $# -eq 0 ]]; then
  cat >&2 <<'MSG'
Usage:
  make link-accounts ARGS="link   --base a@example.com --alias b@example.jp [--dry-run]"
  make link-accounts ARGS="unlink --alias b@example.jp [--dry-run]"
  make link-accounts ARGS="list   [--base a@example.com]"
MSG
  exit 1
fi
# 管理者CLIはローカルEmulatorではなくデプロイ先プロジェクトのFirestoreを直接対象にする。
env -u FIRESTORE_EMULATOR_HOST go run ./cmd/link-accounts --project="$PROJECT_ID" "$@"
