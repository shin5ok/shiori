# 管理者名寄せCLI（cmd/link-accounts）仕様書（T2・確定）

## 1. 目的と変動要素（Goal / Complexity & Scalability）
- 目的: 管理者がターミナル（および T3 の `make link-accounts ARGS="..."`）から、名寄せの登録・解除・一覧確認・事前確認（`--dry-run`）を実行できるようにする。
- 増え続ける要素（変動要素 / スケール軸）: 管理者が操作する名寄せ件数（通常は数件〜数十件、1 ベース最大 5 件）。
- 時間・メモリを増やさない方針（計算量・空間量）:
  - 1 回の CLI 呼び出しで 1 サブコマンド（`link` / `unlink` / `list`）のみを実行し、不要な全件スキャンを行わない。

## 2. 仕組みとルール（Contract & Models）

### 2.1 覚えている情報（状態モデル / State Model）
- 持つ情報/状態（State）: なし（ステートレス CLI。全状態は Firestore 上の T1 操作経由で管理）。
- 持たない情報: ローカルキャッシュファイルや認証情報の保存。

### 2.2 データモデル（Data Model / CLI 引数）
- 呼び出し形式（**Q5=A 確定**）:
  - `go run ./cmd/link-accounts --project=<PROJECT_ID> link --base <EMAIL|ID> --alias <EMAIL|ID> [--dry-run]`
  - `go run ./cmd/link-accounts --project=<PROJECT_ID> unlink --alias <EMAIL|ID> [--dry-run]`
  - `go run ./cmd/link-accounts --project=<PROJECT_ID> list [--base <EMAIL|ID>]`
  - （※ `link --project=<PROJECT_ID> ...` の順でも受け付けられるよう、または `--project` をサブコマンド前または後に統一して明確に検証する）

| 引数 / フラグ | 型 | 必須 / デフォルト | 制約・説明 |
|---|---|---|---|
| `command` | positional | 必須 | `link` / `unlink` / `list` |
| `--project` | string | 必須 | 対象 Google Cloud プロジェクト ID（`scripts/link-accounts.sh` が自動付与） |
| `--base` | string | `link` 時必須 / `list` 時任意 | ベースアカウントのメールまたは 64 桁 `loginID` |
| `--alias` | string | `link` / `unlink` 時必須 | サブアカウントのメールまたは 64 桁 `loginID` |
| `--dry-run` | bool | 任意（`false`） | `true` のときは書き込まず予定内容のみ表示 |

### 2.3 操作（公開操作と事前・事後条件 / Operations & Contract）
- `run(ctx, args, db, stdout, stderr) error`（テスト容易性のため `main()` から分離）
  - やること: 引数を検証し、T1 のストアインターフェースを呼び出して結果を出力する。
  - 前提条件（事前条件）:
    - `[R-01]` `--project` が空でなく、`command` が `link` / `unlink` / `list` のいずれかで、必要な `--base` / `--alias` が揃っていること。
    - `[R-02]` `--dry-run` が指定されている場合は `dryRun=true` をストアへ渡し、出力に `dry-run=true` を含めること。
  - 結果の保証（事後条件）:
    - `[R-03]` `link` 成功時は `base_id` / `login_id` / `email` / `dry-run` を出力し、終了コード `0` で終了する。
    - `[R-04]` `unlink` 成功時は解除した `base_id` / `login_id` / `email` / `dry-run` を出力し、終了コード `0` で終了する。
    - `[R-05]` `list` 成功時は名寄せ一覧を 1 行 1 件で整形出力し、0 件なら「名寄せはありません」を出力して終了コード `0` で終了する。

### 2.4 必ず守ること（不変条件 / Invariants）
- `[I-01]` エラー時は `run` が非 `nil` エラーを返し、`main()` は非 `0` 終了コードで終了すること。
- `[I-02]` トークンやセッションハッシュ等の秘密情報を標準出力・標準エラーに出力しないこと。

## 3. 責務 / スコープ外（Responsibility / Non-Goals）
- この仕組みの責務: CLI 引数パース、入力検証、T1 ストア呼び出し、分かりやすい結果/エラー出力。
- スコープ外（Non-Goals）:
  - `Makefile` および `scripts/link-accounts.sh` の編集（T3 に分離）
  - Firestore の直接トランザクション実装（T1 に集約）
  - IAP ポリシー更新（**Q3=A 確定**）
  - 既存ブックマーク移行（**Q2=A 確定**）

## 4. 異常時のふるまい（エッジケース / Failure Modes）
- `[E-01]` `--project` 未指定、または不明なコマンド・未知フラグ指定時は使い方を stderr へ出してエラーを返す。
- `[E-02]` `link` で `--base` または `--alias` が空、不正形式、または同一指定のときはストアを呼ばずにエラーを返す。
- `[E-03]` ストアから `ErrLinkLimit` / `ErrLinkRejected` / `ErrNotFound` が返った場合、原因が分かる日本語メッセージを stderr（または戻り値エラー）に返し非 `0` 終了する（二重登録も **Q4=B** に従いエラー非 `0` 終了）。
- `[E-04]` コンテキストキャンセルや DB 接続エラー時はタイムアウト付きで失敗し、原因を返す。

## 5. テスト設計と完了の条件（Test Design & E2E Review）

### 5.1 自動テスト設計（ルール ID × 確認すること）

| ルールID | テスト種別 | 確認すること（やさしい言葉） | 入力・条件の例 | 期待する結果 |
|---|---|---|---|---|
| `[R-01]` | 単体 | 必須フラグが揃っている場合のみ処理が進む | `--project p link --base a@x.com --alias b@y.jp` | ストア `AdminLink` が 1 回呼ばれる |
| `[R-02]` | 単体 | `--dry-run` がストアへ正しく渡り出力に明示される | `--dry-run` 付き `link` / `unlink` | `dryRun=true` で出力に `dry-run=true` |
| `[R-03]` | 単体 | 登録成功時に `base_id` / `login_id` / `email` が出る | 正常系モック | 出力に各項目が含まれ `nil` |
| `[R-04]` | 単体 | 解除成功時に解除対象情報が出る | 正常系モック | 出力に解除情報が含まれ `nil` |
| `[R-05]` | 単体 | 一覧表示が 0 件・複数件の両方で動作する | 空スライス / 2 件 | 0 件案内 / 2 行出力で `nil` |
| `[I-01]` | 単体 | ストアエラー時に CLI もエラーを返す | モックがエラー返却 | `run` が非 `nil` エラーを返す |
| `[I-02]` | 単体 | 出力に機密ハッシュやトークン値が含まれない | 正常系出力の検査 | 不要な秘密情報が出力に含まれない |
| `[E-01]` | 単体 | `--project` 漏れ・不正コマンドでエラー | `--project ""`, `foo` | 使い方付きエラーを返す |
| `[E-02]` | 単体 | 欠落・不正メール・同一指定でストアを呼ばずエラー | `--base a@x.com --alias a@x.com` | ストア呼び出し 0 回でエラー |
| `[E-03]` | 単体 | `ErrLinkLimit` / `ErrLinkRejected` / `ErrNotFound` を日本語で説明 | 各 sentinel error | 理由が分かるメッセージを返す |
| `[E-04]` | 単体 | キャンセル済み `ctx` や接続失敗でエラーを返す | cancelled `ctx` | 非 `nil` エラーを返す |

### 5.2 最後の E2E レビュー確認シナリオ

| シナリオID | 確認したいこと | 事前準備 | 操作手順 | 期待値 | 確認方法 |
|---|---|---|---|---|---|
| `E2E-01` | `--dry-run` で安全に事前確認できる | `.env` に `PROJECT_ID` 設定 | `make link-accounts ARGS="link --base ... --alias ... --dry-run"` | 予定内容と `dry-run=true` が表示され DB は変化しない | 手動確認 |
| `E2E-02` | 本実行で登録→二重登録エラー→一覧→解除まで完結する | 同上 | `link` → 同ペアで `link` → `list` → `unlink` → `list` | 初回成功、2 回目はエラー非 0、一覧に表示、解除後に消える | 手動確認 |

### 5.3 完了の条件（Definition of Done）
- `go test -json -race ./cmd/link-accounts/...` で上記 5.1 の全ルール ID が通過すること
- 外部通信・本番 Firestore に依存せず単体テストが完走すること

## 6. 割り切りポイント（トレードオフ / Trade-offs）
- **単発 Go CLI（`cmd/migrate-titles` 方式）を採用**: 常駐管理 API や管理 Web 画面を増やさず、既存運用の `ADC` + `PROJECT_ID` で完結するシンプルさを優先。
- **`--project` + サブコマンド + `ARGS`（Q5=A）**: 既存 `make migrate-titles ARGS=--dry-run` と同じ操作感に揃える。
