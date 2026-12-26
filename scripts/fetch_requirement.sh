#!/usr/bin/env bash
# Backlog Issue / Markdown ファイル / URL の 3 ソースからビジネス要件を統一フォーマット
# （specs/<REQ_ID>/intake.md）へ取り込むインテークスクリプト。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

SOURCE_TYPE=""
SOURCE_REF=""
REQ_ID=""
FIXTURES_DIR=""
FROM_FILE=""

usage() {
  cat <<EOF
Usage:
  $(basename "$0") <BKLG-142 | path/to/req.md | https://...> [--id REQ_ID]
  $(basename "$0") --backlog <ISSUE_KEY> [--from-fixtures <dir>]
  $(basename "$0") --markdown <file.md> [--id REQ_ID]
  $(basename "$0") --url <https://...> [--id REQ_ID] [--from-file <local-html-or-md>]

Options:
  --backlog KEY        Fetch from Backlog issue (delegates to fetch_backlog.sh)
  --markdown FILE      Ingest a local Markdown / text requirement file
  --url URL            Fetch a requirement from an http(s) URL
  --id REQ_ID          Override generated requirement ID (directory name under specs/)
  --from-fixtures DIR  Offline fixture directory (issue.json & comments.json) for --backlog
  --from-file FILE     Offline local file fixture for --url
  -h, --help           Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --backlog)
      SOURCE_TYPE="backlog"
      SOURCE_REF=${2:-}
      shift 2
      ;;
    --markdown)
      SOURCE_TYPE="markdown"
      SOURCE_REF=${2:-}
      shift 2
      ;;
    --url)
      SOURCE_TYPE="url"
      SOURCE_REF=${2:-}
      shift 2
      ;;
    --id)
      REQ_ID=${2:-}
      shift 2
      ;;
    --from-fixtures)
      FIXTURES_DIR=${2:-}
      shift 2
      ;;
    --from-file)
      FROM_FILE=${2:-}
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      echo "ERROR: Unknown option: $1" >&2
      exit 1
      ;;
    *)
      if [[ -n "$SOURCE_REF" ]]; then
        echo "ERROR: Multiple requirement sources specified: $1" >&2
        exit 1
      fi
      SOURCE_REF="$1"
      shift
      ;;
  esac
done

if [[ -z "$SOURCE_REF" ]]; then
  echo "ERROR: 要件ソース（Backlog キー / Markdown パス / URL）を指定してください" >&2
  usage >&2
  exit 1
fi

# ソース種別が明示されていない場合は入力から自動判別する
if [[ -z "$SOURCE_TYPE" ]]; then
  if [[ "$SOURCE_REF" =~ ^https?:// ]]; then
    SOURCE_TYPE="url"
  elif [[ -f "$SOURCE_REF" ]]; then
    SOURCE_TYPE="markdown"
  elif [[ "$SOURCE_REF" =~ \.(md|markdown|txt)$ ]]; then
    SOURCE_TYPE="markdown"
  else
    SOURCE_TYPE="backlog"
  fi
fi

# 安全なディレクトリ名（REQ_ID）へ正規化するヘルパー
sanitize_id() {
  local raw="$1"
  local cleaned
  cleaned=$(printf '%s' "$raw" | sed -E 's/\.(md|markdown|html|htm|txt)$//i; s/[^A-Za-z0-9._-]+/-/g; s/^-+//; s/-+$//')
  printf '%s' "${cleaned:-REQ-1}"
}

# HTML から script/style を除いて読みやすい Markdown テキストへ抽出する
html_to_markdown() {
  local src_file="$1"
  python3 - "$src_file" <<'PY'
import re, sys
from html.parser import HTMLParser
from pathlib import Path

raw = Path(sys.argv[1]).read_text(encoding="utf-8", errors="replace")
# HTML タグを含まない Markdown / プレーンテキストならそのまま返す
if not re.search(r"<(html|body|head|h[1-6]|p|div|article|main)\b", raw, re.IGNORECASE):
    sys.stdout.write(raw.strip() + "\n")
    sys.exit(0)

class Extractor(HTMLParser):
    def __init__(self) -> None:
        super().__init__()
        self.skip_depth = 0
        self.chunks: list[str] = []

    def handle_starttag(self, tag: str, attrs) -> None:
        t = tag.lower()
        if t in ("script", "style", "noscript"):
            self.skip_depth += 1
        elif self.skip_depth == 0:
            if t in ("h1", "h2", "h3", "h4"):
                level = int(t[1])
                self.chunks.append("\n\n" + "#" * level + " ")
            elif t == "li":
                self.chunks.append("\n- ")
            elif t in ("p", "div", "br", "tr", "section", "article"):
                self.chunks.append("\n")

    def handle_endtag(self, tag: str) -> None:
        t = tag.lower()
        if t in ("script", "style", "noscript") and self.skip_depth > 0:
            self.skip_depth -= 1
        elif self.skip_depth == 0 and t in ("h1", "h2", "h3", "h4", "p"):
            self.chunks.append("\n")

    def handle_data(self, data: str) -> None:
        if self.skip_depth == 0:
            text = re.sub(r"[ \t\r\n]+", " ", data)
            if text.strip():
                self.chunks.append(text.strip() + " ")

p = Extractor()
p.feed(raw)
out = "".join(p.chunks)
out = re.sub(r"[ \t]+\n", "\n", out)
out = re.sub(r"\n{3,}", "\n\n", out).strip()
sys.stdout.write(out + "\n")
PY
}

case "$SOURCE_TYPE" in
  backlog)
    REQ_ID="${REQ_ID:-$SOURCE_REF}"
    FETCH_BACKLOG="${SCRIPT_DIR}/fetch_backlog.sh"
    if [[ -n "$FIXTURES_DIR" ]]; then
      "$FETCH_BACKLOG" "$SOURCE_REF" --from-fixtures "$FIXTURES_DIR" >/dev/null
    else
      "$FETCH_BACKLOG" "$SOURCE_REF" >/dev/null
    fi
    # 統一メタヘッダを先頭に付与する
    OUT_DIR="specs/${REQ_ID}"
    mkdir -p "$OUT_DIR"
    TMP_BODY=$(cat "specs/${SOURCE_REF}/intake.md")
    cat <<EOF > "${OUT_DIR}/intake.md"
---
req_id: ${REQ_ID}
source_type: backlog
source_ref: ${SOURCE_REF}
---

${TMP_BODY}
EOF
    echo "Saved: ${OUT_DIR}/intake.md"
    ;;

  markdown)
    if [[ ! -f "$SOURCE_REF" ]]; then
      echo "ERROR: Markdown ファイルが見つかりません: ${SOURCE_REF}" >&2
      exit 1
    fi
    if [[ -z "$REQ_ID" ]]; then
      REQ_ID=$(sanitize_id "$(basename "$SOURCE_REF")")
    fi
    OUT_DIR="specs/${REQ_ID}"
    mkdir -p "$OUT_DIR"
    {
      cat <<EOF
---
req_id: ${REQ_ID}
source_type: markdown
source_ref: ${SOURCE_REF}
---

EOF
      cat "$SOURCE_REF"
    } > "${OUT_DIR}/intake.md"
    echo "Saved: ${OUT_DIR}/intake.md"
    ;;

  url)
    if [[ ! "$SOURCE_REF" =~ ^https?:// ]]; then
      echo "ERROR: --url には http:// または https:// の URL を指定してください: ${SOURCE_REF}" >&2
      exit 1
    fi
    if [[ -z "$REQ_ID" ]]; then
      URL_PATH="${SOURCE_REF%%\?*}"
      URL_PATH="${URL_PATH%%#*}"
      URL_PATH="${URL_PATH%/}"
      URL_TAIL="${URL_PATH##*/}"
      REQ_ID=$(sanitize_id "$URL_TAIL")
    fi
    OUT_DIR="specs/${REQ_ID}"
    mkdir -p "$OUT_DIR"
    RAW_FILE="${OUT_DIR}/raw_source"
    if [[ -n "$FROM_FILE" ]]; then
      if [[ ! -f "$FROM_FILE" ]]; then
        echo "ERROR: --from-file が見つかりません: ${FROM_FILE}" >&2
        exit 1
      fi
      cp "$FROM_FILE" "$RAW_FILE"
    else
      curl -fsSL "$SOURCE_REF" > "$RAW_FILE"
    fi
    {
      cat <<EOF
---
req_id: ${REQ_ID}
source_type: url
source_ref: ${SOURCE_REF}
---

EOF
      html_to_markdown "$RAW_FILE"
    } > "${OUT_DIR}/intake.md"
    rm -f "$RAW_FILE"
    echo "Saved: ${OUT_DIR}/intake.md"
    ;;

  *)
    echo "ERROR: 未対応のソース種別です: ${SOURCE_TYPE}" >&2
    exit 1
    ;;
esac
