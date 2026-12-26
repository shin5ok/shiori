# 管理者名寄せストア操作 仕様書（T1・確定）

## 1. 目的と変動要素（Goal / Complexity & Scalability）
- 目的: 確認メールの承認を経由せず、管理者のコマンドラインから Firestore の `account_links` に名寄せ情報を直接登録・一覧・解除できるようにする。
- 増え続ける要素（変動要素 / スケール軸）: ベースアカウント数、名寄せ登録数（ただし 1 ベースアカウントあたり上限 `MaxLinkedAccounts = 5` 件）。
- 時間・メモリを増やさない方針（計算量・空間量 / Time & Space Complexity）:
  - 登録・解除はドキュメント ID 直接参照と `base_id` / `email` 等価クエリのみで行い、全コレクション走査を避ける（1 ベースあたり最大 5 件の有界データ）。
  - 一覧取得は `base` 指定時に `base_id == baseID` で絞り込む。

## 2. 仕組みとルール（Contract & Models）

### 2.1 覚えている情報（状態モデル / State Model）
- 持つ情報/状態（State）:
  - 既存の `account_links/{loginID}`（`base_id`, `email`, `created_at`）のみを使用。
  - `loginID` の逆引きには既存の `sessions`（`email`, `login_id`）および `api_tokens`（`email`, `user.id`）を読み取り専用で参照する（**Q1=A 確定**）。
- 持たない情報:
  - 新規コレクション（メール予約テーブル・監査履歴テーブル）は作らない。
  - 確認メール送信状態・招待トークンは作成しない。

### 2.2 データモデル（Data Model / Class & Struct）
- モデル名: `AccountLink`（既存 `internal/store/links.go` を再利用）
  - 種別: struct（データのみ）
  - 可変性: immutable（登録・解除で作成/削除）
  - 役割: ログイン ID（Google `sub` のハッシュ）からベースアカウント ID への紐づけ
  - フィールド:

| フィールド名 | 型 | 必須 / デフォルト | 制約・説明 |
|---|---|---|---|
| `LoginID` | string | 必須（Doc ID） | 空文字不可、`^[a-f0-9]{64}$` |
| `BaseID` | string | 必須 | 名寄せ先のベースアカウント ID（`^[a-f0-9]{64}$`） |
| `Email` | string | 必須 | 小文字・前後空白除去済みのメールアドレス |
| `CreatedAt` | timestamp | 必須 | 登録時刻（UTC） |

### 2.3 操作（公開操作と事前・事後条件 / Operations & Contract）
- `ResolveLoginID(ctx, identifier string) (loginID, email string, err error)`
  - やること: `identifier` が 64 桁小文字 16 進文字列なら `loginID` としてそのまま返す（`email` は空）。メールアドレス形式なら小文字化・前後空白除去したうえで `sessions`（`email == normalized`、未期限切れを優先）および `api_tokens`（`email == normalized`）から一意な `loginID` を解決する。
  - 前提条件（事前条件）:
    - `[R-01]` `identifier` が有効なメールアドレス形式または 64 桁小文字 16 進 ID であること。
  - 結果の保証（事後条件）:
    - `[R-02]` 一意な `loginID` が見つかった場合はその `loginID`（と正規化済み `email`）を返す。見つからない場合は `ErrNotFound`、複数の異なる `loginID` が一致した場合は `ErrLinkRejected` を返す。
- `AdminLink(ctx, baseInput, aliasInput string, dryRun bool) (AccountLink, error)`
  - やること: `baseInput` と `aliasInput` を `ResolveLoginID` で解決し、トランザクション内で `account_links/{aliasLoginID}` を作成する（`dryRun=true` では検証と予定内容の返却のみ行い書き込まない）。
  - 結果の保証（事後条件）:
    - `[R-03]` `dryRun=true` のときは Firestore へ一切書き込まず、登録予定の `AccountLink` を返す。
    - `[R-04]` 通常時は `account_links/{aliasLoginID}` を `BaseID: baseLoginID`, `Email: aliasEmail`, `CreatedAt: now(UTC)` で作成する。`aliasInput` が 64 桁 ID 直接指定で `email` が空の場合は空文字にせず既存 `account_links` / `sessions` から取得できない限り `ErrLinkRejected`（または `--alias-email` 等の補完なしなら必須メールエラー）で拒否する。
- `AdminUnlink(ctx, aliasInput string, dryRun bool) (AccountLink, error)`
  - やること: `aliasInput` が 64 桁 ID なら `account_links/{aliasInput}` を直接参照し、メールなら `account_links` の `email == normalized` で検索して削除する（`dryRun=true` では削除しない）。
  - 結果の保証（事後条件）:
    - `[R-05]` 対象リンクが存在すれば削除（`dryRun=true` では削除予定を返却）して `AccountLink` を返す。
- `AdminListLinks(ctx, baseInput string) ([]AccountLink, error)`
  - やること: `baseInput` が空なら `account_links` 全件、指定ありなら `ResolveLoginID` 後に `base_id == baseID` で絞り込んで `CreatedAt` 昇順で返す。0 件なら空スライスを返す。
  - `[R-06]` 0 件でもエラーにせず空スライスを返す。

### 2.4 必ず守ること（不変条件 / Invariants）
- `[I-01]` 1 つのベースアカウントあたりの名寄せ件数は `MaxLinkedAccounts`（5 件）を超えないこと（トランザクション内で保証）。
- `[I-02]` チェーン（A→B→C）、循環（A→B→A）、自己リンク（A→A）を作らないこと。
- `[I-03]` 既に名寄せ済み（同一ペアを含む）の `aliasLoginID` を上書きせず、`ErrLinkRejected` を返すこと（**Q4=B 確定**）。
- `[I-04]` 既存 `account_links` ドキュメント構造と完全互換で、Web UI（`/settings/accounts`）や既存 `Resolve` / `LinkedAccounts` / `HasLinkedEmail` でそのまま参照・解除できること。

## 3. 責務 / スコープ外（Responsibility / Non-Goals）
- この仕組みの責務: Firestore 上の `account_links` の検証・登録・解除・一覧取得と、既存 `sessions` / `api_tokens` からの `loginID` 解決。
- スコープ外（Non-Goals）:
  - 既存 `internal/store/links.go` の変更
  - アプリ層（`internal/app/`）の変更（**Q1=A 確定**）
  - 既存ブックマークのデータ移行（**Q2=A 確定**）
  - IAP ポリシーの更新（**Q3=A 確定**）
  - 確認メール送信（Gmail / SendGrid）

## 4. 異常時のふるまい（エッジケース / Failure Modes）
- `[E-01]` 空文字・不正形式のメール/ID、または `base` と `alias` が同一（メール比較・`loginID` 比較の両方）の場合は書込前にエラーを返す。
- `[E-02]` `sessions` / `api_tokens` から `loginID` が見つからない（未ログイン・セッション期限切れ）場合は `ErrNotFound` を返し、書き込まない。
- `[E-03]` ベースアカウントの名寄せ件数が既に 5 件なら `ErrLinkLimit` を返す。
- `[E-04]` 同一ペアの二重登録・他ベースへの所属済み・ベースとして他アカウントを保持中のサブ・すでにサブのベース指定時はすべて `ErrLinkRejected` を返す（**Q4=B 確定**）。
- `[E-05]` 解除対象が存在しない場合は `ErrNotFound` を返す。
- `[E-06]` 1 つのメールアドレスに複数の異なる `loginID` が一致した場合は `ErrLinkRejected` を返し、誤紐づけを防ぐ。

## 5. テスト設計と完了の条件（Test Design & E2E Review）

### 5.1 自動テスト設計（ルール ID × 確認すること）

| ルールID | テスト種別 | 確認すること（やさしい言葉） | 入力・条件の例 | 期待する結果 |
|---|---|---|---|---|
| `[R-01]` | 単体 | 大文字・前後空白付きのメールや 64 桁 ID が正しく判定される | `" Base@Example.com "`, 64 桁 hex | 正規化または ID として受理される |
| `[R-02]` | 結合 | `sessions` / `api_tokens` から `loginID` が一意に解決される | `sessions` に登録済みのメール | 対応する `loginID` と正規化メールが返る |
| `[R-03]` | 結合 | `dryRun=true` では DB に書き込まない | `AdminLink(..., true)` | 予定リンクが返り `account_links` は空のまま |
| `[R-04]` | 結合 | 正常登録で `account_links` が作成される | `base`, `alias`（`dryRun=false`） | `Link(aliasID)` で `BaseID == baseID` が返る |
| `[R-05]` | 結合 | 解除で `account_links` が削除され、`dryRun=true` では消えない | メール / ID 指定の `AdminUnlink` | `dryRun` は残存、本実行後は `ErrNotFound` |
| `[R-06]` | 結合 | 0 件・複数件の一覧取得が正しく動く | 空 DB / 2 件登録済み | 空スライス / `CreatedAt` 昇順 2 件 |
| `[I-01]` | 結合 | 6 件目の名寄せ登録が拒否される | 既に 5 件登録済み | `ErrLinkLimit` が返り 5 件のまま |
| `[I-02]` | 結合 | 自己リンク・チェーン・循環が拒否される | A→A, A→B→C, A→B→A | `ErrLinkRejected` を返す |
| `[I-03]` | 結合 | 同一ペアの再登録や他ベースからの上書きが拒否される | 登録済みペアを再登録 | `ErrLinkRejected` を返す |
| `[I-04]` | 結合 | 既存 `LinkedAccounts` / `HasLinkedEmail` と互換がある | 管理者登録後に既存関数を呼ぶ | 正しく返る |
| `[E-01]` | 単体 | 空文字・不正形式・同一指定を拒否する | `""`, `"bad"`, 同一メール | エラーを返す |
| `[E-02]` | 結合 | 未ログイン・セッション不在時にエラーになる | DB に存在しないメール | `ErrNotFound` を返し書込なし |
| `[E-03]` | 結合 | 上限超過エラーが返る | 5 件登録済みベースへの追加 | `ErrLinkLimit` |
| `[E-04]` | 結合 | 競合・二重登録エラーが返る | 既登録の `alias` | `ErrLinkRejected` |
| `[E-05]` | 結合 | 未登録リンク解除で `ErrNotFound` | 存在しない `alias` | `ErrNotFound` |
| `[E-06]` | 結合 | 同一メールに複数 `loginID` がある場合は拒否される | 異なる `login_id` の 2 セッション | `ErrLinkRejected` |

### 5.2 最後の E2E レビュー確認シナリオ

| シナリオID | 確認したいこと | 事前準備 | 操作手順 | 期待値 | 確認方法 |
|---|---|---|---|---|---|
| `E2E-01` | CLI 登録後に Web 設定画面に反映される | ベース・サブ双方でログイン済み | `make link-accounts ARGS="link --base ... --alias ..."` 後にベースで `/settings/accounts` を開く | 名寄せ済み一覧にサブのメールが表示される | 手動 / 結合 |
| `E2E-02` | サブでログインするとベースのデータが見える | `E2E-01` 完了後 | サブで `/` を開きアカウントメニューを確認する | ベースのブックマークが表示され「名寄せアカウント」と表示される | 手動 / 結合 |

### 5.3 完了の条件（Definition of Done）
- 上記 5.1 の全ルール ID に対応するテストが `internal/store/admin_links_test.go` に存在し、単体テスト（および Firestore Emulator 起動時の結合テスト）がスキップなく通過すること
- 既存 `internal/store/links.go` と既存テストファイルを変更しないこと

## 6. 割り切りポイント（トレードオフ / Trade-offs）
- **アプリ層無変更（Q1=A）**: `sessions` / `api_tokens` からの逆引きに限定することで変更範囲を最小化。未ログインやセッション期限切れ（7日超）の場合は対象アカウントで一度ログインするか 64 桁 `loginID` を指定する運用とする。
- **過去データ非移行（Q2=A）・IAP 権限非更新（Q3=A）**: 破壊的操作と高権限付与を避け、名寄せレコード管理のみに責務を絞る。
- **二重登録エラー（Q4=B）**: 既登録の見落とし防止を優先し、`ErrLinkRejected` で非 0 終了させる。
