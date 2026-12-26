#!/usr/bin/env bash
# ステップ1（ローカル実行＋docker compose＋GitHub連携）の事前環境チェック＆GitHubラベル初期化スクリプト。
set -euo pipefail

export PATH="${HOME}/.local/bin:${PATH}"

OFFLINE=false
SKIP_SKILLS=false
SKIP_DOCKER=false
SETUP_LABELS=false
AGENT_CLI="${AGENT_CLI:-agy}"

usage() {
  cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Verify local prerequisites for Step 1 (tools, Docker/Compose, gh auth, 5 skills, .gitignore).

Options:
  --offline        Skip GitHub authentication and remote checks
  --skip-skills    Skip checking installed 5 skills under ~/.agents/skills or ./.agents/skills
  --skip-docker    Skip checking Docker daemon and Docker Compose
  --setup-labels   Idempotently create required GitHub PR labels (risk:low, risk:high, auto-merge, requires-human-approval)
  -h, --help       Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --offline) OFFLINE=true; shift ;;
    --skip-skills) SKIP_SKILLS=true; shift ;;
    --skip-docker) SKIP_DOCKER=true; shift ;;
    --setup-labels) SETUP_LABELS=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "ERROR: Unknown option: $1" >&2; exit 1 ;;
  esac
done

FAILURES=0
fail() {
  echo "ERROR: $1" >&2
  FAILURES=$((FAILURES + 1))
}

# 1. 基本コマンドの確認
for cmd in git jq python3; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    fail "必須コマンドが見つかりません: ${cmd}"
  fi
done

if [[ "$OFFLINE" == false ]]; then
  for cmd in gh "$AGENT_CLI"; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
      fail "コマンドが見つかりません: ${cmd}"
    fi
  done
fi

# 2. Docker & Docker Compose の確認
if [[ "$SKIP_DOCKER" == false ]]; then
  if ! command -v docker >/dev/null 2>&1; then
    fail "docker コマンドが見つかりません"
  elif ! docker info >/dev/null 2>&1; then
    fail "Docker デーモンへ接続できません（Docker を起動してください）"
  fi

  if docker compose version >/dev/null 2>&1; then
    echo "[OK] Docker Compose v2 detected"
  elif command -v docker-compose >/dev/null 2>&1; then
    echo "[OK] docker-compose v1 detected"
  else
    fail "docker compose / docker-compose が見つかりません"
  fi
fi

# 3. Git リポジトリと .gitignore の確認
if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  fail "Git リポジトリ内で実行してください"
else
  if ! git show-ref --verify --quiet refs/remotes/origin/main; then
    fail "origin/main が見つかりません（git fetch origin main を実行してください）"
  fi
  if [[ ! -f .gitignore ]] || ! grep -q '\.worktrees' .gitignore || ! grep -q 'artifacts' .gitignore; then
    fail ".gitignore に .worktrees/ と artifacts/ を追加してください"
  fi
fi

# 4. 5 スキル導入確認（グローバルまたはプロジェクト配下）
if [[ "$SKIP_SKILLS" == false ]]; then
  REQUIRED_SKILLS=(
    my-fill-out-spec-md
    backlog-to-pr-plan
    worktree-spec-loop
    independent-spec-verifier
    incident-to-regression
  )
  for sk in "${REQUIRED_SKILLS[@]}"; do
    if [[ ! -f "${HOME}/.agents/skills/${sk}/SKILL.md" && ! -f ".agents/skills/${sk}/SKILL.md" ]]; then
      fail "スキル '${sk}' が未導入です（./scripts/install-all-skills.sh を実行してください）"
    fi
  done
fi

# 5. GitHub 認証と必要ラベルの初期化
if [[ "$OFFLINE" == false ]]; then
  if command -v gh >/dev/null 2>&1; then
    if ! gh auth status >/dev/null 2>&1; then
      fail "GitHub CLI が未認証です（gh auth login を実行してください）"
    elif [[ "$SETUP_LABELS" == true ]]; then
      gh label create "risk:low" --color "0e8a16" --description "Low risk change eligible for auto-merge" --force >/dev/null
      gh label create "risk:high" --color "b60205" --description "High risk change requiring human approval" --force >/dev/null
      gh label create "auto-merge" --color "1d76db" --description "Eligible for automated merge after gates pass" --force >/dev/null
      gh label create "requires-human-approval" --color "d93f0b" --description "Blocked until human engineer approves" --force >/dev/null
      echo "[OK] GitHub labels ensured (risk:low, risk:high, auto-merge, requires-human-approval)"
    fi
  fi
fi

if [[ "$FAILURES" -gt 0 ]]; then
  echo "ERROR: Preflight failed with ${FAILURES} issue(s)." >&2
  exit 1
fi

echo "PREFLIGHT OK"
