#!/usr/bin/env bash
# ステップ1用ローカル CI ゲート（Local Merge Queue ＋ 信頼元ガード ＋ Docker Compose 回帰テスト ＋ 証跡表 ＋ PR連携）。
# クラウド CI 導入前でも、最新 origin/main との仮マージ上で本番同等のゲートをローカル実行できる。
set -euo pipefail
export PYTHONDONTWRITEBYTECODE=1

PLAN=""
TASK_ID=""
BRANCH=""
FULL_TEST_CMD=""
E2E_CMD=""
REPORT_FILES=""
USE_COMPOSE=false
COMPOSE_FILE="docker-compose.test.yml"
COMPOSE_TEST_SERVICE="test"
COMPOSE_E2E_SERVICE="e2e"
PUBLISH_PR=false
AUTO_MERGE_LOW=false
ALLOW_LOCAL_GUARDS=false
GATE_PORT=19000

usage() {
  cat <<EOF
Usage: $(basename "$0") <plans/xxx.json> <TASK_ID> [OPTIONS]

Run full CI gate locally (origin/main guards, detached trial-merge onto origin/main,
full unit/E2E tests optionally inside docker compose, evidence summary, and optional GitHub PR sync).

Options:
  --branch NAME          Target git branch to verify (default: feat/<req_id>-<task_id>)
  --full-test-cmd CMD    Command to run full unit/integration tests in trial-merged tree
  --e2e-cmd CMD          Optional command to run E2E regression tests
  --report-files LIST    Space-separated test report paths (relative to worktree) for summarize_evidence.py
  --use-compose          Execute tests inside docker compose (-f docker-compose.test.yml)
  --compose-file FILE    Compose file path when --use-compose is set (default: docker-compose.test.yml)
  --publish-pr           Push branch, create/update GitHub PR, and post evidence comment
  --auto-merge-low       Auto-merge via 'gh pr merge --squash' ONLY when risk=low (never merges risk=high)
  --allow-local-guards   Fallback to local ./scripts guards if origin/main does not yet contain scripts/
  --gate-port N          Base port for isolated gate compose stack (default: 19000)
  -h, --help             Show this help
EOF
}

POSITIONAL=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --branch) BRANCH=${2:-}; shift 2 ;;
    --full-test-cmd) FULL_TEST_CMD=${2:-}; shift 2 ;;
    --e2e-cmd) E2E_CMD=${2:-}; shift 2 ;;
    --report-files) REPORT_FILES=${2:-}; shift 2 ;;
    --use-compose) USE_COMPOSE=true; shift ;;
    --compose-file) COMPOSE_FILE=${2:-}; shift 2 ;;
    --publish-pr) PUBLISH_PR=true; shift ;;
    --auto-merge-low) AUTO_MERGE_LOW=true; shift ;;
    --allow-local-guards) ALLOW_LOCAL_GUARDS=true; shift ;;
    --gate-port) GATE_PORT=${2:-19000}; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "ERROR: Unknown option: $1" >&2; exit 1 ;;
    *) POSITIONAL+=("$1"); shift ;;
  esac
done

PLAN=${POSITIONAL[0]:-}
TASK_ID=${POSITIONAL[1]:-}
if [[ -z "$PLAN" || -z "$TASK_ID" || ! -f "$PLAN" ]]; then
  echo "ERROR: Usage: local_ci_gate.sh <plans/xxx.json> <TASK_ID> [OPTIONS]" >&2
  exit 1
fi

REPO_ROOT="$(git rev-parse --show-toplevel)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$REPO_ROOT"

KEY=$(jq -r '.req_id // .backlog_key // empty' "$PLAN")
BASE_BRANCH=$(jq -r '.base_branch // "main"' "$PLAN")
TASK_TITLE=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.title // "")' "$PLAN")
SPEC_PATH=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.spec_path // "")' "$PLAN")
SPEC_LEVEL=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.spec_level // "lite")' "$PLAN")
PLAN_VERIFY=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.verify_unit // "")' "$PLAN")
PLAN_E2E=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.verify_e2e // "")' "$PLAN")
PLAN_REPORTS=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | ((.report_files // []) | if type=="array" then join(" ") else tostring end)' "$PLAN")
REVERSIBLE=$(jq -r --arg id "$TASK_ID" '.tasks[] | select(.id==$id) | (.reversible_strategy // "git-revert")' "$PLAN")

[[ -n "$BRANCH" ]] || BRANCH="feat/${KEY,,}-${TASK_ID,,}"
[[ -n "$FULL_TEST_CMD" ]] || FULL_TEST_CMD="$PLAN_VERIFY"
[[ -n "$E2E_CMD" ]] || E2E_CMD="$PLAN_E2E"
[[ -n "$REPORT_FILES" ]] || REPORT_FILES="$PLAN_REPORTS"

if ! git rev-parse --verify --quiet "$BRANCH" >/dev/null; then
  echo "ERROR: 対象ブランチが見つかりません: ${BRANCH}" >&2
  exit 1
fi

git fetch origin "$BASE_BRANCH" >/dev/null 2>&1 || true

# Docker Compose コマンド自動検出（v2 / v1 両対応）
COMPOSE_BIN=()
if [[ "$USE_COMPOSE" == true ]]; then
  if docker compose version >/dev/null 2>&1; then
    COMPOSE_BIN=(docker compose)
  elif command -v docker-compose >/dev/null 2>&1; then
    COMPOSE_BIN=(docker-compose)
  else
    echo "ERROR: --use-compose 指定時は docker compose / docker-compose が必要です" >&2
    exit 1
  fi
fi

# 信頼元（origin/main）のガードスクリプトを実行するヘルパー
run_trusted_script() {
  local script_rel="$1"
  shift
  if git cat-file -e "origin/${BASE_BRANCH}:${script_rel}" 2>/dev/null; then
    git show "origin/${BASE_BRANCH}:${script_rel}" | bash -s -- "$@"
  elif [[ "$ALLOW_LOCAL_GUARDS" == true && -f "${REPO_ROOT}/${script_rel}" ]]; then
    bash "${REPO_ROOT}/${script_rel}" "$@"
  else
    echo "ERROR: 信頼元 origin/${BASE_BRANCH}:${script_rel} が見つかりません（初回のみ --allow-local-guards を指定してください）" >&2
    exit 1
  fi
}

GATE_WT=$(mktemp -d "${TMPDIR:-/tmp}/loop-gate-${KEY}-${TASK_ID}-XXXXXX")
GATE_COMPOSE_PROJECT="gate_${KEY,,}_${TASK_ID,,}"
OUT_DIR="${REPO_ROOT}/artifacts/${KEY}-${TASK_ID}"
mkdir -p "$OUT_DIR"

cleanup() {
  if [[ "$USE_COMPOSE" == true && -f "${GATE_WT}/${COMPOSE_FILE}" ]]; then
    (
      cd "$GATE_WT"
      COMPOSE_PROJECT_NAME="$GATE_COMPOSE_PROJECT" "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" --profile e2e down -v --remove-orphans >/dev/null 2>&1 || true
    )
  fi
  chmod -R u+w "$GATE_WT" 2>/dev/null || true
  git worktree remove --force "$GATE_WT" >/dev/null 2>&1 || rm -rf "$GATE_WT"
  git worktree prune >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ----------------------------------------------------------------------
# Step 1: 対象ブランチ単体に対する信頼元ガード＆リスク分類
# ----------------------------------------------------------------------
git worktree add --detach "$GATE_WT" "$BRANCH" >/dev/null 2>&1
RISK_OUT=$(
  cd "$GATE_WT"
  run_trusted_script "scripts/check_test_integrity.sh" "origin/${BASE_BRANCH}" >/dev/null
  run_trusted_script "scripts/classify_risk.sh" "origin/${BASE_BRANCH}"
)
RISK=$(printf '%s\n' "$RISK_OUT" | awk -F= '$1=="risk"{print $2}')
REASONS=$(printf '%s\n' "$RISK_OUT" | awk -F= '$1=="reasons"{print $2}')
printf '%s\n' "$RISK_OUT" > "${OUT_DIR}/risk.env"

# ----------------------------------------------------------------------
# Step 2: ローカル仮マージ検証（Local Merge Queue 相当）
# ----------------------------------------------------------------------
(
  cd "$GATE_WT"
  git checkout -q --detach "origin/${BASE_BRANCH}"
  if ! git merge --no-commit --no-ff "$BRANCH" >/dev/null 2>&1; then
    echo "ERROR: 最新 origin/${BASE_BRANCH} との仮マージでコンフリクトが発生しました（ブランチをリベースしてください）" >&2
    exit 1
  fi

  mkdir -p artifacts
  export COMPOSE_PROJECT_NAME="$GATE_COMPOSE_PROJECT"
  export APP_PORT="$GATE_PORT"
  export DB_PORT="$((GATE_PORT + 1))"

  if [[ "$USE_COMPOSE" == true ]]; then
    if [[ ! -f "$COMPOSE_FILE" ]]; then
      echo "ERROR: Compose ファイルが見つかりません: ${COMPOSE_FILE}" >&2
      exit 1
    fi
    "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" up -d --build --wait db
    if [[ -n "$FULL_TEST_CMD" ]]; then
      "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" build "$COMPOSE_TEST_SERVICE"
      "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" run --rm -T "$COMPOSE_TEST_SERVICE" bash -c "$FULL_TEST_CMD"
    fi
    if [[ -n "$E2E_CMD" ]]; then
      "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" up -d --build --wait app
      "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" --profile e2e build "$COMPOSE_E2E_SERVICE"
      "${COMPOSE_BIN[@]}" -f "$COMPOSE_FILE" --profile e2e run --rm -T "$COMPOSE_E2E_SERVICE" bash -c "$E2E_CMD"
    fi
  else
    if [[ -n "$FULL_TEST_CMD" ]]; then
      bash -c "$FULL_TEST_CMD"
    fi
    if [[ -n "$E2E_CMD" ]]; then
      bash -c "$E2E_CMD"
    fi
  fi

  # --------------------------------------------------------------------
  # Step 3: 多言語テスト証跡の集約（summarize_evidence.py）
  # --------------------------------------------------------------------
  if [[ -n "$REPORT_FILES" ]]; then
    # shellcheck disable=SC2206
    REPORTS=($REPORT_FILES)
    SPEC_ARGS=()
    if [[ "$SPEC_LEVEL" == "full" && -n "$SPEC_PATH" && -f "$SPEC_PATH" ]]; then
      SPEC_ARGS=(--spec "$SPEC_PATH")
    fi
    if git cat-file -e "origin/${BASE_BRANCH}:scripts/summarize_evidence.py" 2>/dev/null; then
      git show "origin/${BASE_BRANCH}:scripts/summarize_evidence.py" | python3 - \
        "${SPEC_ARGS[@]}" \
        --output-json "${OUT_DIR}/verify-report.json" \
        --output-md "${OUT_DIR}/summary.md" \
        "${REPORTS[@]}" >/dev/null
    else
      python3 "${REPO_ROOT}/scripts/summarize_evidence.py" \
        "${SPEC_ARGS[@]}" \
        --output-json "${OUT_DIR}/verify-report.json" \
        --output-md "${OUT_DIR}/summary.md" \
        "${REPORTS[@]}" >/dev/null
    fi
  fi
)

echo "risk=${RISK}"
echo "reasons=${REASONS}"
echo "LOCAL GATE PASS (${KEY}-${TASK_ID}: risk=${RISK}, reasons=${REASONS})"

# ----------------------------------------------------------------------
# Step 4: リスク判定に応じた PR 公開 / 自動マージ / 人間承認停止
# ----------------------------------------------------------------------
if [[ "$PUBLISH_PR" == true ]]; then
  git push -u origin "$BRANCH"
  LABEL="risk:low,auto-merge"
  [[ "$RISK" == "high" ]] && LABEL="risk:high,requires-human-approval"

  SUMMARY_MD=""
  [[ -f "${OUT_DIR}/summary.md" ]] && SUMMARY_MD=$(cat "${OUT_DIR}/summary.md")
  PR_BODY=$(cat <<EOF
- Req: ${KEY} / Task: ${TASK_ID}
- Risk: **${RISK}** (reasons: \`${REASONS}\`)
- Reversible: \`${REVERSIBLE}\`
- Local Gate: PASSED (trial-merged onto \`origin/${BASE_BRANCH}\`)

${SUMMARY_MD}
EOF
)
  EXISTING_PR=$(gh pr list --head "$BRANCH" --state open --json number --jq '.[0].number // empty')
  if [[ -n "$EXISTING_PR" ]]; then
    gh pr comment "$EXISTING_PR" --body "$PR_BODY"
    PR_NUM="$EXISTING_PR"
  else
    if [[ -n "$TASK_TITLE" ]]; then
      PR_URL=$(gh pr create --head "$BRANCH" --base "$BASE_BRANCH" --title "$TASK_TITLE" --label "$LABEL" --body "$PR_BODY")
    else
      PR_URL=$(gh pr create --head "$BRANCH" --base "$BASE_BRANCH" --fill --label "$LABEL" --body "$PR_BODY")
    fi
    PR_NUM="${PR_URL##*/}"
  fi
  echo "Published PR #${PR_NUM} (risk=${RISK})"
fi

if [[ "$RISK" == "high" ]]; then
  echo "HUMAN APPROVAL REQUIRED: risk=high (reasons=${REASONS}) — 自動マージを実行せず停止しました（必須②）"
  exit 0
fi

if [[ "$AUTO_MERGE_LOW" == true && "$PUBLISH_PR" == true ]]; then
  MERGE_SUBJECT="${TASK_TITLE:-feat}"
  if [[ "$MERGE_SUBJECT" != *"(${KEY}-${TASK_ID})"* ]]; then
    MERGE_SUBJECT="${MERGE_SUBJECT} (${KEY}-${TASK_ID})"
  fi
  gh pr merge "$PR_NUM" --squash --subject "$MERGE_SUBJECT"
  git push origin --delete "$BRANCH" >/dev/null 2>&1 || true
  echo "Auto-merged Low-Risk PR #${PR_NUM} via squash merge"
  CLEANUP_RUNNER="${REPO_ROOT}/scripts/run_worktree_loop.sh"
  [[ -x "$CLEANUP_RUNNER" ]] || CLEANUP_RUNNER="${SCRIPT_DIR}/run_worktree_loop.sh"
  "$CLEANUP_RUNNER" "$PLAN" "$TASK_ID" --cleanup || true
  git branch -D "$BRANCH" >/dev/null 2>&1 || true
  git fetch origin "$BASE_BRANCH" >/dev/null 2>&1 || true
fi
