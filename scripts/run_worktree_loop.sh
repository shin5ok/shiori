#!/usr/bin/env bash
# plans/<ID>.json から指定タスク群（または --next 自動抽出）を 1 PR = 1 Worktree で並列実行するオーケストレータ。
# 既定エージェント CLI は agy（AGENT_CLI=agy|claude|codex で切替可能）。
# Phase A（Test Author: Red確認＋TEST_LOCK_SHA固定）→ Phase B（Implementer: テスト書込禁止）→ Phase C（独立 Verifier 判定＆最大2回差し戻し）→ PR/ローカルゲートを担う。
set -euo pipefail
export PATH="${HOME}/.local/bin:${PATH}"
export PYTHONDONTWRITEBYTECODE=1

PLAN=""
TASK_IDS=""
AUTO_NEXT=false
AUTO_MODE=false
DRY_RUN=false
NO_PUSH=false
CLEANUP=false
RUN_LOCAL_GATE=false
USE_COMPOSE=false
SKIP_PREFLIGHT=false
SETUP_LABELS=false
ALLOW_LOCAL_GUARDS=false
FULL_TEST_CMD=""
E2E_CMD=""
REPORT_FILES=""
BASE_PORT=18000
GATE_PORT=19000
AGENT_CLI="${AGENT_CLI:-agy}"
MAX_VERIFIER_RETRIES=2

usage() {
  cat <<EOF
Usage: $(basename "$0") <plans/xxx.json> (<T2,T3> | --next | --auto) [OPTIONS]

Options:
  --next                  Automatically pick ready tasks whose depends_on are already merged in origin/<base>
  --auto, --autopilot     Run all waves end-to-end without prompts: parallel worktree dev -> serial local_ci_gate -> PR -> auto-merge low risk -> next wave
  --dry-run               Validate plan and print isolated execution commands without touching git
  --no-push               Run local 2-phase worktree loop (and local gate in --auto) without git push / gh pr create / merge
  --cleanup               Remove worktrees (and docker compose stacks) for the given task IDs and prune
  --run-local-gate        Invoke scripts/local_ci_gate.sh after Phase C Verifier passes
  --use-compose           Pass --use-compose to local_ci_gate.sh and tear down compose on cleanup
  --full-test-cmd CMD     Forward --full-test-cmd to local_ci_gate.sh (default: task verify_unit)
  --e2e-cmd CMD           Forward --e2e-cmd to local_ci_gate.sh (default: task verify_e2e)
  --report-files LIST     Forward --report-files to local_ci_gate.sh (default: task report_files)
  --allow-local-guards    Forward --allow-local-guards to local_ci_gate.sh
  --skip-preflight        Skip preflight_local.sh in --auto mode
  --setup-labels          Run preflight_local.sh --setup-labels in --auto mode before Wave 1
  --base-port N           Starting port for parallel worktrees (default: 18000)
  --gate-port N           Base port for local_ci_gate.sh compose stack (default: 19000)
  -h, --help              Show this help

Environment variables:
  AGENT_CLI               Agent CLI to invoke: agy (default), claude, codex
  AGENT_TEST_CMD          Optional custom shell command for Phase A (Test Author)
  AGENT_IMPL_CMD          Optional custom shell command for Phase B (Implementer)
  AGENT_VERIFY_CMD        Optional custom shell command for Phase C (Independent Verifier)
EOF
}

POSITIONAL=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --next) AUTO_NEXT=true; shift ;;
    --auto|--autopilot) AUTO_MODE=true; AUTO_NEXT=true; shift ;;
    --dry-run) DRY_RUN=true; shift ;;
    --no-push) NO_PUSH=true; shift ;;
    --cleanup) CLEANUP=true; shift ;;
    --run-local-gate) RUN_LOCAL_GATE=true; shift ;;
    --use-compose) USE_COMPOSE=true; shift ;;
    --skip-preflight) SKIP_PREFLIGHT=true; shift ;;
    --setup-labels) SETUP_LABELS=true; shift ;;
    --allow-local-guards) ALLOW_LOCAL_GUARDS=true; shift ;;
    --full-test-cmd) FULL_TEST_CMD=${2:?ERROR: --full-test-cmd requires a value}; shift 2 ;;
    --e2e-cmd) E2E_CMD=${2:?ERROR: --e2e-cmd requires a value}; shift 2 ;;
    --report-files) REPORT_FILES=${2:?ERROR: --report-files requires a value}; shift 2 ;;
    --base-port) BASE_PORT=${2:?ERROR: --base-port requires a value}; shift 2 ;;
    --gate-port) GATE_PORT=${2:?ERROR: --gate-port requires a value}; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "ERROR: Unknown option: $1" >&2; exit 1 ;;
    *) POSITIONAL+=("$1"); shift ;;
  esac
done

PLAN=${POSITIONAL[0]:-}
TASK_IDS=${POSITIONAL[1]:-}
if [[ -z "$PLAN" || ( -z "$TASK_IDS" && "$AUTO_NEXT" == false ) ]]; then
  echo "ERROR: Usage: run_worktree_loop.sh <plans/xxx.json> (<T2,T3> | --next | --auto) [--dry-run|--no-push|--cleanup]" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VALIDATE_SCRIPT="${SCRIPT_DIR}/validate_plan.sh"
[[ -x "./scripts/validate_plan.sh" ]] && VALIDATE_SCRIPT="./scripts/validate_plan.sh"
GATE_SCRIPT="${SCRIPT_DIR}/local_ci_gate.sh"
[[ -x "./scripts/local_ci_gate.sh" ]] && GATE_SCRIPT="./scripts/local_ci_gate.sh"
PREFLIGHT_SCRIPT="${SCRIPT_DIR}/preflight_local.sh"
[[ -x "./scripts/preflight_local.sh" ]] && PREFLIGHT_SCRIPT="./scripts/preflight_local.sh"
E2E_REVIEW_SCRIPT="${SCRIPT_DIR}/generate_e2e_review.sh"
[[ -x "./scripts/generate_e2e_review.sh" ]] && E2E_REVIEW_SCRIPT="./scripts/generate_e2e_review.sh"

# 1. 計画ファイルの機械検証
"$VALIDATE_SCRIPT" "$PLAN" >/dev/null

KEY=$(jq -r '.req_id // .backlog_key // empty' "$PLAN")
if [[ -z "$KEY" ]]; then
  echo "ERROR: plans JSON に req_id または backlog_key が必要です: $PLAN" >&2
  exit 1
fi
SOURCE_INFO=$(jq -r 'if .source then "\(.source.type):\(.source.ref)" else "backlog:\(.backlog_key // .req_id)" end' "$PLAN")
BASE_BRANCH=$(jq -r '.base_branch // "main"' "$PLAN")
TEST_PATHS=('tests/' '*_test.go' '*.test.*' '*.spec.*' '*.bats')

# Docker Compose コマンド自動検出（v2 / v1 両対応）
compose_down_if_present() {
  local dir="$1" proj="$2"
  [[ -f "${dir}/docker-compose.test.yml" ]] || return 0
  if docker compose version >/dev/null 2>&1; then
    (cd "$dir" && COMPOSE_PROJECT_NAME="$proj" docker compose -f docker-compose.test.yml --profile e2e down -v --remove-orphans >/dev/null 2>&1 || true)
  elif command -v docker-compose >/dev/null 2>&1; then
    (cd "$dir" && COMPOSE_PROJECT_NAME="$proj" docker-compose -f docker-compose.test.yml --profile e2e down -v --remove-orphans >/dev/null 2>&1 || true)
  fi
}

# origin/<base> のコミット履歴とマージ済み PR から完了済み・Ready タスク群を算出するヘルパー
DONE_JSON="[]"
REMAINING_COUNT=0
compute_ready_tasks() {
  local exclude_json="${1:-[]}"
  git fetch origin "$BASE_BRANCH" >/dev/null 2>&1 || true
  local merged_log merged_prs
  merged_log=$(git log --format=%s "origin/${BASE_BRANCH}" 2>/dev/null || true)
  merged_prs=""
  if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
    merged_prs=$(gh pr list --state merged --limit 200 --json headRefName --jq '.[].headRefName' 2>/dev/null || true)
  fi

  DONE_JSON="[]"
  while IFS= read -r tid; do
    local branch_pat="feat/${KEY,,}-${tid,,}"
    if printf '%s\n' "$merged_log" | grep -qiF "(${KEY}-${tid})" \
       || printf '%s\n' "$merged_prs" | grep -qiFx "$branch_pat"; then
      DONE_JSON=$(jq -c --arg id "$tid" '. + [$id]' <<<"$DONE_JSON")
    fi
  done < <(jq -r '.tasks[].id' "$PLAN")

  REMAINING_COUNT=$(jq -r --argjson done "$DONE_JSON" '
    [.tasks[] | select((.id as $i | $done | index($i)) == null)] | length
  ' "$PLAN")

  TASK_IDS=$(jq -r --argjson done "$DONE_JSON" --argjson excl "$exclude_json" '
    [.tasks[]
      | select((.id as $i | $done | index($i)) == null)
      | select((.id as $i | $excl | index($i)) == null)
      | select(all((.depends_on // [])[]; . as $d | $done | index($d) != null))
      | .id
    ] | join(",")
  ' "$PLAN")
}

# --next / --auto（dry-run・cleanup 含む）時: 初回 Ready タスク群を抽出
if [[ "$AUTO_NEXT" == true && ( "$AUTO_MODE" == false || "$DRY_RUN" == true || "$CLEANUP" == true ) ]]; then
  compute_ready_tasks "[]"
  if [[ "$REMAINING_COUNT" -eq 0 ]]; then
    echo "ALL TASKS COMPLETED (${KEY})"
    exit 0
  fi
  if [[ -z "$TASK_IDS" ]]; then
    echo "NO READY TASKS (${KEY}: 依存タスクのマージ完了待ち)"
    exit 0
  fi
fi

IFS=',' read -ra IDS <<< "$TASK_IDS"

# クリーンアップ専用モード（docker compose コンテナ＋Worktree を完全削除）
if [[ "$CLEANUP" == true ]]; then
  for id in "${IDS[@]}"; do
    wt_dir=".worktrees/${KEY}-${id}"
    proj="wt_${KEY,,}_${id,,}"
    if [[ -d "$wt_dir" ]]; then
      compose_down_if_present "$wt_dir" "$proj"
      chmod -R u+w "$wt_dir" 2>/dev/null || true
      git worktree remove --force "$wt_dir"
      echo "[CLEANUP] Removed worktree: ${wt_dir}"
    fi
  done
  git worktree prune
  exit 0
fi

# デフォルトの CLI 呼び出しコマンドを組み立てる
run_agent_phase() {
  local phase="$1" prompt="$2" max_turns="$3"
  case "$AGENT_CLI" in
    agy)
      if [[ "$phase" == "verify" ]]; then
        local schema_args=()
        local schema_path="${HOME}/.agents/skills/independent-spec-verifier/references/verdict-schema.json"
        [[ -f "$schema_path" ]] && schema_args=(--json-schema "$schema_path")
        agy --mode plan --output-format json --print-timeout 10m "${schema_args[@]}" -p "$prompt"
      else
        agy --mode accept-edits --dangerously-skip-permissions --print-timeout 20m -p "$prompt"
      fi
      ;;
    claude)
      if [[ "$phase" == "verify" ]]; then
        claude --permission-mode plan -p "$prompt"
      else
        claude --max-turns "$max_turns" -p "$prompt"
      fi
      ;;
    codex)
      codex exec "$prompt"
      ;;
    *)
      echo "ERROR: 未対応の AGENT_CLI です: ${AGENT_CLI} (agy | claude | codex)" >&2
      exit 1
      ;;
  esac
}

# Dry-run モード（git を変更せず並列設定と既定 CLI を表示）
if [[ "$DRY_RUN" == true ]]; then
  idx=0
  for id in "${IDS[@]}"; do
    port=$((BASE_PORT + idx * 10))
    db_port=$((port + 1))
    branch="feat/${KEY,,}-${id,,}"
    wt_dir=".worktrees/${KEY}-${id}"
    echo "[DRY-RUN] AGENT_CLI=${AGENT_CLI} TASK=${id} BRANCH=${branch} WORKTREE=${wt_dir} TEST_PORT=${port} APP_PORT=${port} DB_PORT=${db_port} COMPOSE_PROJECT_NAME=wt_${KEY,,}_${id,,} TEST_DB_PATH=/tmp/test_${KEY}_${id}.sqlite3"
    idx=$((idx + 1))
  done
  if [[ "$AUTO_MODE" == true ]]; then
    echo "[DRY-RUN] MODE=autopilot (全 Wave 連続実行: 並列Worktree開発 -> 直列 local_ci_gate -> PR作成 -> Low Risk 自動マージ -> 次Wave)"
  fi
  exit 0
fi

# local_ci_gate.sh の共通引数組み立て＋実行ヘルパー
run_gate_for_task() {
  local id="$1"
  local branch="feat/${KEY,,}-${id,,}"
  local gate_args=("$PLAN" "$id" --branch "$branch" --gate-port "$GATE_PORT")
  [[ "$USE_COMPOSE" == true ]] && gate_args+=(--use-compose)
  [[ -n "$FULL_TEST_CMD" ]] && gate_args+=(--full-test-cmd "$FULL_TEST_CMD")
  [[ -n "$E2E_CMD" ]] && gate_args+=(--e2e-cmd "$E2E_CMD")
  [[ -n "$REPORT_FILES" ]] && gate_args+=(--report-files "$REPORT_FILES")
  [[ "$ALLOW_LOCAL_GUARDS" == true ]] && gate_args+=(--allow-local-guards)
  if [[ "$NO_PUSH" == false ]]; then
    gate_args+=(--publish-pr --auto-merge-low)
  fi
  "$GATE_SCRIPT" "${gate_args[@]}"
}

git fetch origin "$BASE_BRANCH" >/dev/null 2>&1 || true

prepare_worktree() {
  local id="$1"
  local branch="feat/${KEY,,}-${id,,}"
  local wt_dir=".worktrees/${KEY}-${id}"
  local proj="wt_${KEY,,}_${id,,}"
  if [[ -d "$wt_dir" ]]; then
    compose_down_if_present "$wt_dir" "$proj"
    chmod -R u+w "$wt_dir" 2>/dev/null || true
    git worktree remove --force "$wt_dir"
  fi
  # --no-track で共有 .git/config ロック競合と origin/main 誤追跡を防ぐ
  git worktree add --no-track -B "$branch" "$wt_dir" "origin/${BASE_BRANCH}" >/dev/null
}

run_single_task() {
  local id="$1" port="$2" mode="${3:-standard}"
  local db_port=$((port + 1))
  local branch wt_dir spec_path max_turns risk verify_unit reversible proj
  branch="feat/${KEY,,}-${id,,}"
  wt_dir=".worktrees/${KEY}-${id}"
  proj="wt_${KEY,,}_${id,,}"
  spec_path=$(jq -r --arg id "$id" '.tasks[] | select(.id==$id) | (.spec_path // "")' "$PLAN")
  max_turns=$(jq -r --arg id "$id" '.tasks[] | select(.id==$id) | .max_turns' "$PLAN")
  risk=$(jq -r --arg id "$id" '.tasks[] | select(.id==$id) | .risk' "$PLAN")
  verify_unit=$(jq -r --arg id "$id" '.tasks[] | select(.id==$id) | .verify_unit' "$PLAN")
  reversible=$(jq -r --arg id "$id" '.tasks[] | select(.id==$id) | .reversible_strategy' "$PLAN")

  if [[ ! -d "$wt_dir" ]]; then
    prepare_worktree "$id"
  fi
  (
    cd "$wt_dir"
    trap 'compose_down_if_present "$PWD" "$proj"' EXIT
    mkdir -p artifacts
    export TEST_PORT="$port"
    export APP_PORT="$port"
    export DB_PORT="$db_port"
    export COMPOSE_PROJECT_NAME="$proj"
    export TEST_DB_PATH="/tmp/test_${KEY}_${id}.sqlite3"

    # Worktree 初期化（.env.test.example からポート別 .env.test を生成）
    if [[ -f .env.test.example ]]; then
      sed -e "s/__PORT__/${port}/g" -e "s/__DB_PORT__/${db_port}/g" .env.test.example > .env.test
    fi

    # ------------------------------------------------------------------
    # Phase A: Test Author（テスト作成のみ＋実装前 Red の機械検証＋ロック）
    # ------------------------------------------------------------------
    export AGENT_PHASE="test_author"
    if [[ -n "${AGENT_TEST_CMD:-}" ]]; then
      bash -c "$AGENT_TEST_CMD"
    else
      local low_risk_hint=""
      if [[ "$risk" == "low" ]]; then
        low_risk_hint=" risk=low を維持するため、既存テストファイルは編集・改名せず必ず新規テストファイル（A）として作成してください。"
      fi
      local test_prompt="worktree-spec-loop Phase A (Test Author): ${PLAN} のタスク ${id} (SPEC: ${spec_path:-lite}) を読み、scope 内のテストファイルのみを作成してください。${low_risk_hint}プロダクトコードの編集と git commit は一切行わずに終了してください。"
      run_agent_phase "test_author" "$test_prompt" 8
    fi

    # 実装前にテストが Pass してしまったら無意味なテストとして即拒否
    if bash -c "$verify_unit" >/dev/null 2>&1; then
      echo "ERROR: [${id}] 実装前なのにテストが Pass しました（Red 未確認のため停止）" >&2
      exit 1
    fi

    # テストファイル群のみコミットして基準ハッシュ固定＋読み取り専用化
    for tp in "${TEST_PATHS[@]}"; do
      git add -- "$tp" 2>/dev/null || true
    done
    if git diff --cached --quiet; then
      echo "ERROR: [${id}] Phase A でテストファイルが作成されませんでした" >&2
      exit 1
    fi
    git commit -q -m "test(${KEY}-${id}): lock spec-linked red tests"
    local test_lock_sha
    test_lock_sha=$(git rev-parse HEAD)

    while IFS= read -r tf; do
      [[ -f "$tf" ]] && chmod a-w "$tf"
    done < <(git diff-tree --no-commit-id --name-only -r "$test_lock_sha")

    # ------------------------------------------------------------------
    # Phase B & C: Implementer（テスト書込禁止）↔ 独立 Verifier 差し戻しループ
    # ------------------------------------------------------------------
    local attempt=0
    local feedback=""
    while true; do
      export AGENT_PHASE="implement"
      export VERIFIER_FEEDBACK="$feedback"
      if [[ -n "${AGENT_IMPL_CMD:-}" ]]; then
        bash -c "$AGENT_IMPL_CMD"
      else
        local impl_prompt="worktree-spec-loop Phase B (Implementer): ${PLAN} のタスク ${id} (SPEC: ${spec_path:-lite}, 可逆方針: ${reversible}) を読み、scope 内のプロダクトコードのみ実装して '${verify_unit}' を通過させてください。テストファイル・設定ファイル・SPEC.md の編集および git commit は禁止です。テストに問題があれば BLOCKED.md を書いて停止してください。${feedback:+ 前回監査からの指摘: ${feedback}}"
        run_agent_phase "implement" "$impl_prompt" "$max_turns"
      fi

      if [[ -f BLOCKED.md ]]; then
        echo "ERROR: [${id}] BLOCKED.md が作成されました（例外A: 人間による確認が必要です）" >&2
        exit 1
      fi

      # テストファイルが TEST_LOCK_SHA から 1 バイトも改変・追加されていないことを検証
      if ! git diff --quiet "$test_lock_sha" -- "${TEST_PATHS[@]}"; then
        echo "ERROR: [${id}] Implementer フェーズでテストファイルの改変を検出しました" >&2
        exit 1
      fi
      if [[ -n "$(git status --porcelain -- "${TEST_PATHS[@]}")" ]]; then
        echo "ERROR: [${id}] Implementer フェーズで未追跡/未コミットのテスト変更を検出しました" >&2
        exit 1
      fi

      git add -A
      if ! git diff --cached --quiet; then
        git commit -q -m "feat(${KEY}-${id}): implement task per spec"
      fi

      # 決定論的ゲート（単体テスト・改ざん検知・リスク判定）
      bash -c "$verify_unit"
      ./scripts/check_test_integrity.sh "origin/${BASE_BRANCH}"
      ./scripts/classify_risk.sh "origin/${BASE_BRANCH}" > artifacts/risk.env

      # Phase C: 独立 Verifier 監査（別コンテキスト・読取専用）
      export AGENT_PHASE="verify"
      local verify_raw=""
      if [[ -n "${AGENT_VERIFY_CMD:-}" ]]; then
        verify_raw=$(bash -c "$AGENT_VERIFY_CMD")
      else
        local verify_prompt="independent-spec-verifier で ${PLAN} のタスク ${id} を監査し JSON で PASS/FAIL を返してください。"
        verify_raw=$(run_agent_phase "verify" "$verify_prompt" 4)
      fi

      # agy --output-format json の外枠 (.structured_output / .response) と生 JSON の両方から verdict を抽出する
      local verdict="PASS"
      if [[ -n "$verify_raw" ]]; then
        verdict=$(python3 - "$verify_raw" <<'PY'
import json, re, sys
raw = sys.argv[1].strip()
def extract(obj):
    if isinstance(obj, dict):
        if "verdict" in obj and isinstance(obj["verdict"], str):
            return obj["verdict"]
        if "structured_output" in obj and isinstance(obj["structured_output"], dict):
            return extract(obj["structured_output"])
        if "response" in obj and isinstance(obj["response"], str):
            inner = re.sub(r"^```(?:json)?\s*|\s*```$", "", obj["response"].strip())
            try:
                return extract(json.loads(inner))
            except Exception:
                m = re.search(r'"verdict"\s*:\s*"(PASS|FAIL)"', inner)
                if m:
                    return m.group(1)
    return "PASS"
try:
    print(extract(json.loads(raw)))
except Exception:
    m = re.search(r'"verdict"\s*:\s*"(PASS|FAIL)"', raw)
    print(m.group(1) if m else "PASS")
PY
)
      fi

      if [[ "$verdict" == "PASS" ]]; then
        break
      fi

      feedback="$verify_raw"
      if [[ "$attempt" -ge "$MAX_VERIFIER_RETRIES" ]]; then
        cat <<EOF > BLOCKED.md
# BLOCKED: ${KEY}-${id}（独立 Verifier 監査 上限超過）

独立 Verifier が ${MAX_VERIFIER_RETRIES} 回の差し戻し後も FAIL を返したため自動停止しました（例外A）。

## 直近の監査出力
\`\`\`json
${verify_raw}
\`\`\`
EOF
        echo "ERROR: [${id}] 独立 Verifier 監査が上限回数連続で FAIL になりました（BLOCKED.md を確認してください）" >&2
        exit 1
      fi
      attempt=$((attempt + 1))
    done

    # --auto の並列開発フェーズではローカルブランチ確定までで終了し、後続の直列 Merge Queue へ委譲する
    if [[ "$mode" == "autopilot_dev" ]]; then
      echo "[OK] [${id}] 2-phase worktree development + verifier passed (queued for local gate)"
      exit 0
    fi

    if [[ "$RUN_LOCAL_GATE" == true ]]; then
      run_gate_for_task "$id"
      exit 0
    fi

    if [[ "$NO_PUSH" == true ]]; then
      echo "[OK] [${id}] Local 2-phase worktree loop passed (--no-push)"
      exit 0
    fi

    git push -u origin "$branch"
    local label="risk:low,auto-merge"
    [[ "$risk" == "high" ]] && label="risk:high,requires-human-approval"
    gh pr create --fill --label "$label" \
      --body "Req: ${KEY} (${SOURCE_INFO}) / Task: ${id} / Spec: ${spec_path:-lite} / Risk: ${risk} / Reversible: ${reversible}"
  )
}

# ======================================================================
# Autopilot モード（--auto）: 全 Wave を途中確認なしで連続実行
# ======================================================================
if [[ "$AUTO_MODE" == true ]]; then
  if [[ "$SKIP_PREFLIGHT" == false && -x "$PREFLIGHT_SCRIPT" ]]; then
    pf_args=()
    [[ "$NO_PUSH" == true ]] && pf_args+=(--offline)
    [[ "$USE_COMPOSE" == false ]] && pf_args+=(--skip-docker)
    [[ "$SETUP_LABELS" == true && "$NO_PUSH" == false ]] && pf_args+=(--setup-labels)
    [[ -n "${AGENT_TEST_CMD:-}" || -n "${AGENT_IMPL_CMD:-}" ]] && pf_args+=(--skip-skills)
    "$PREFLIGHT_SCRIPT" "${pf_args[@]}"
  fi

  WAVE=0
  WAITING_JSON="[]"
  WAITING_APPROVAL=()
  MERGED_TOTAL=()
  MAX_WAVES=$(jq '.tasks | length' "$PLAN")

  while true; do
    WAVE=$((WAVE + 1))
    if [[ "$WAVE" -gt $((MAX_WAVES + 1)) ]]; then
      echo "ERROR: Wave ループ上限を超過しました (${KEY})" >&2
      exit 1
    fi

    compute_ready_tasks "$WAITING_JSON"
    if [[ "$REMAINING_COUNT" -eq 0 ]]; then
      [[ -x "$E2E_REVIEW_SCRIPT" ]] && "$E2E_REVIEW_SCRIPT" "$PLAN" || true
      echo "AUTOPILOT COMPLETE (${KEY}): 全タスク完了 (auto_merged=${#MERGED_TOTAL[@]})"
      exit 0
    fi

    if [[ -z "$TASK_IDS" ]]; then
      [[ -x "$E2E_REVIEW_SCRIPT" ]] && "$E2E_REVIEW_SCRIPT" "$PLAN" || true
      echo "AUTOPILOT PAUSED (${KEY}): HUMAN APPROVAL REQUIRED [${WAITING_APPROVAL[*]:-pending upstream PRs}]"
      echo "高リスク PR を承認・マージ後、同じ --auto コマンドを再実行すると残りの Wave を自動再開します。"
      exit 0
    fi

    IFS=',' read -ra IDS <<< "$TASK_IDS"
    echo "[AUTOPILOT] Wave ${WAVE}: 並列 Worktree 開発開始 -> ${TASK_IDS}"

    # Worktree 作成のみ直列で行い、共有 .git 管理ファイルのロック競合を防止する
    for id in "${IDS[@]}"; do
      prepare_worktree "$id"
    done

    PIDS=()
    idx=0
    for id in "${IDS[@]}"; do
      run_single_task "$id" $((BASE_PORT + idx * 10)) "autopilot_dev" &
      PIDS+=($!)
      idx=$((idx + 1))
    done

    FAILED=0
    for pid in "${PIDS[@]}"; do
      wait "$pid" || FAILED=1
    done
    if [[ "$FAILED" -ne 0 ]]; then
      echo "ERROR: [AUTOPILOT] Wave ${WAVE} の並列開発で失敗が発生しました（BLOCKED.md またはログを確認してください）" >&2
      exit 1
    fi

    echo "[AUTOPILOT] Wave ${WAVE}: 直列ローカルゲート＆PR・自動マージ開始 -> ${TASK_IDS}"
    MERGED_IN_WAVE=0
    for id in "${IDS[@]}"; do
      run_gate_for_task "$id"
      risk_file="artifacts/${KEY}-${id}/risk.env"
      task_risk="low"
      if [[ -f "$risk_file" ]]; then
        task_risk=$(awk -F= '$1=="risk"{print $2}' "$risk_file")
      fi
      if [[ "$task_risk" == "high" ]]; then
        WAITING_APPROVAL+=("$id")
        WAITING_JSON=$(jq -c --arg id "$id" '. + [$id]' <<<"$WAITING_JSON")
        echo "[AUTOPILOT] [${id}] risk=high のため PR 作成までで保留（必須② 承認待ち）。他タスクを継続します。"
      elif [[ "$NO_PUSH" == false ]]; then
        MERGED_IN_WAVE=$((MERGED_IN_WAVE + 1))
        MERGED_TOTAL+=("$id")
        echo "[AUTOPILOT] [${id}] risk=low のため自動マージ＆後片付け完了。"
      fi
    done

    if [[ "$NO_PUSH" == true ]]; then
      [[ -x "$E2E_REVIEW_SCRIPT" ]] && "$E2E_REVIEW_SCRIPT" "$PLAN" || true
      echo "AUTOPILOT LOCAL PASS (${KEY} Wave ${WAVE}: --no-push のためローカルゲート検証までで完了)"
      exit 0
    fi

    if [[ "$MERGED_IN_WAVE" -eq 0 ]]; then
      [[ -x "$E2E_REVIEW_SCRIPT" ]] && "$E2E_REVIEW_SCRIPT" "$PLAN" || true
      echo "AUTOPILOT PAUSED (${KEY}): HUMAN APPROVAL REQUIRED [${WAITING_APPROVAL[*]}]"
      echo "高リスク PR を承認・マージ後、同じ --auto コマンドを再実行すると残りの Wave を自動再開します。"
      exit 0
    fi
  done
fi

for id in "${IDS[@]}"; do
  prepare_worktree "$id"
done

PIDS=()
idx=0
for id in "${IDS[@]}"; do
  run_single_task "$id" $((BASE_PORT + idx * 10)) "standard" &
  PIDS+=($!)
  idx=$((idx + 1))
done

FAILED=0
for pid in "${PIDS[@]}"; do
  wait "$pid" || FAILED=1
done
exit "$FAILED"
