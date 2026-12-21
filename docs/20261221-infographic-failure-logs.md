# 図解生成の失敗ログ表示 設計書

日付: 2026-12-21

## ゴール

ブックマークごとの図解（インフォグラフィック）作成の失敗を、WebUI 上のログリンクから確認できるようにする。

## Contract

- WebUI のブックマークごとに、図解の作成に失敗した際のログを表示する。
- 前提条件: 直前の図解の作成が失敗している（`infographic_status == "failed"`）。
- 事後条件: ログを確認して、任意に表示を閉じることができる。

## Invariants

- ログ量は最大 **100 行** かつ **10KB（10,240 バイト）以内**（UTF-8 バイト長・改行含む）。超過分は破棄し、`truncated: true` を記録する。
- 別のタブやブラウザで同じリンクをクリックしたときも、どちらも正常に動作する（ステートレスな `GET` エンドポイント）。

## Scope

- 図解の作成失敗時、「図解を作成できませんでした。再試行できます。」の横に「ログ」リンクを表示する。
- 「ログ」リンクをクリックしたときに該当ログを取得し、読みやすく整形して表示する。
- 表示後に閉じる操作で表示を閉じる。
- ログがない／取得できない場合はその旨を代わりに表示する。

## Scope 外

- ログの保存期間・ライフサイクル管理。

## トレードオフ

- 同時に大量のクライアントからログリンクを押された際のパフォーマンスは考慮しない（読み取り専用）。
- 導入前の過去ジョブのログは Firestore に存在しないため「見つかりませんでした」と表示される。

## アーキテクチャ設計

### 1. ログ保存先: Firestore（`infographic_logs/{articleID}`）

既存の `infographic_images/{articleID}` と同様、記事本体（`Article`）を肥大化させないよう別ドキュメントに保存する。

- 追加 IAM / API が不要（`shiori-runtime` の `roles/datastore.user` を再利用）。
- ローカル開発（Firestore Emulator）で本番と同等に動作確認・テスト可能。
- 記事ごとに最新ジョブ分を上書き保存する。

```go
type InfographicLog struct {
    ArticleID string    `firestore:"article_id"`
    Lines     []string  `firestore:"lines"`
    Truncated bool      `firestore:"truncated"`
    UpdatedAt time.Time `firestore:"updated_at"`
}
```

### 2. ログ収集（`internal/infographic/log.go` / `internal/app/infographic_worker.go` / `internal/content/gemini_infographic.go`）

- `infographic.LogBuffer` を導入し、スレッドセーフに構造化ログ行を追記する。
- 100 行または 10KB を超える追記は破棄し、`Truncated = true` とする。
- `generationCostContext` と同様に `context` 経由でロガーを渡すことで、既存インターフェース変更を最小化する。
- 記録対象:
  - タイムスタンプ（UTC ISO8601 秒単位）
  - 処理ステップ（開始 / 構成案作成 / 画像生成 / 校閲 / 画像検証 / 完了・失敗）
  - モデル名・リージョン・HTTP ステータス・API エラー概要（サイズ制限付き）
- 記録しないもの: アクセストークン、API キー、記事本文、プロンプト全文。
- 失敗時の `FinishInfographicImage` と同じ流れ（または直後）で `SaveInfographicLog` を呼び出して永続化する。

### 3. HTTP API（`internal/app/infographic.go` / `internal/app/app.go`）

- エンドポイント: `GET /articles/{id}/infographic/log`
- アクセス制御: `requireSession` + `Own`（ログイン済みかつ当該ブックマーク所有者のみ）。
- レスポンスヘッダ: `Cache-Control: private, no-store`, `X-Content-Type-Options: nosniff`
- コンテンツネゴシエーション:
  - `Accept` が `application/json` を含む場合: JSON を返す。
    - `200 OK`: `{ "lines": ["..."], "truncated": false, "updated_at": "..." }`
    - `404 Not Found`: `{ "error": "このジョブのログは見つかりませんでした。" }`
    - `500 Internal Server Error`: `{ "error": "ログを取得できませんでした。" }`
  - ブラウザで直接開いた場合（別タブなど）: `text/plain; charset=utf-8` で整形表示する。

### 4. WebUI（`internal/web/templates/page.html` / `internal/web/static/app.js` / `internal/web/static/app.css`）

- `infographic-message` の直後に、失敗時のみ表示する「ログ」リンク（`<a class="infographic-log-link" href="/articles/{id}/infographic/log">`）を配置する。
- リンククリック時に `Accept: application/json` で `GET /articles/{id}/infographic/log` を呼び出し、開閉パネル（`<div class="infographic-log-panel" hidden>`）に `textContent` で安全に表示する。
- ヘッダーにタイトルと「閉じる」ボタンを配置する。
- 404 の場合は「このジョブのログは見つかりませんでした。」、通信エラー・500 の場合は「ログを取得できませんでした。時間をおいて再試行してください。」を表示する。
- 再試行で `infographic_status` が `queued` / `processing` / `ready` に変わった場合は「ログ」リンクとパネルを非表示にする。

## テスト・完了条件

- `internal/infographic`: `LogBuffer` の 100 行 / 10KB 上限（UTF-8 マルチバイト含む）の境界テスト。
- `internal/store`: `SaveInfographicLog` / `GetInfographicLog` の保存・取得・上書きテスト。
- `internal/app`: `GET /articles/{id}/infographic/log` の 200 / 404 / 未ログイン / 他人ブックマーク / エラー時のテスト、`InfographicWorker` 失敗時のログ記録テスト。
- `internal/content`: `APIError` のレスポンス概要抽出や `GenerateInfographic` のログ記録テスト。
- 完了条件: 図解生成を失敗させ、「ログ」リンクをクリックして整形されたログが読め、「閉じる」で閉じられること。
