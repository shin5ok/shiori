# 一括レビュー資料（Gate 1 / 必須①）: REQ-ADMIN-LINK

## 1. 今回できるようになること（全体像）
- 確認メールを送らなくても、管理者が `make` コマンドから Firestore へ直接書き込み、別々のアカウント（例: `xxx@example.com` と `yyy@example.jp`）の名寄せを登録・確認・解除できるようになります。
- 事前確認用の `--dry-run` を用意し、誤操作を防ぎます。
- **今回やらないこと**: メール送信の廃止・削除、管理用 Web 画面の追加、既存ブックマークの自動削除・破壊的変更（過去データ移行の要否は下記「決めてほしいこと」で確認）。

> 補足: 作業ツリーには別依頼の SendGrid 対応の未コミット変更が残っています。本計画（`REQ-ADMIN-LINK`）の実装とは分離して扱います。

---

## 2. PR の分け方と実行順サマリ（確定）

| 順番（Wave） | Task ID | やること | リスク / 自動マージ | 万が一の戻し方 | 対象ファイル（scope） |
|---|---|---|---|---|---|
| Wave 1 | **T1** | ストア層に管理者名寄せ操作（登録・解除・一覧）とテストを追加 | Low / 自動マージ可 | `git-revert` | `internal/store/admin_links.go`, `internal/store/admin_links_test.go` |
| Wave 2 | **T2** | 管理者名寄せ CLI（`cmd/link-accounts`）と単体テストを追加 | Low / 自動マージ可 | `git-revert` | `cmd/link-accounts/main.go`, `cmd/link-accounts/main_test.go` |
| Wave 3 | **T3** | `Makefile` ターゲットと `scripts/link-accounts.sh` およびテストを追加 | **High / 人間承認必須** | `git-revert` | `Makefile`, `scripts/link-accounts.sh`, `scripts/link_accounts_test.go` |

- 旧 T3（アプリ層のログイン名寄せ解決拡張）は **Q1=A** の決定により除外し、旧 T4 を **T3** に繰り上げました。
- 確定済みの決定事項: **Q1=A（`sessions`/`api_tokens` から解決・アプリ無変更） / Q2=A（既存ブックマーク移行なし） / Q3=A（DB 書き込みのみ・IAP は別管理） / Q4=B（二重登録はエラー非 0） / Q5=A（`make link-accounts ARGS="..."` 形式）**。

---

## 3. 各 PR の SPEC 設計とテスト設計の要点

### T1: 管理者名寄せストア操作（`full`）
- 仕様書: [specs/REQ-ADMIN-LINK/T1/SPEC.md](file:///home/shin5ok/repos/shiori/specs/REQ-ADMIN-LINK/T1/SPEC.md)
- 主なルール:
  - `R-01`〜`R-05`: メール正規化と同一禁止、`dryRun` 非書込、既存ルールに沿った登録、再実行安全性、解除と `ErrNotFound`
  - `I-01`〜`I-04`: 上限 5 件、チェーン/循環/自己リンク禁止、他ベースからの上書き禁止、既存 Web UI との互換性
  - `E-01`〜`E-05`: 不正入力、解決不能時の中途半端書込防止、上限超過、競合、未登録解除
- 自動テスト: 単体・Firestore Emulator 結合テスト（既存 `links.go` と既存テストは不変）
- E2E 確認案: CLI 登録後に `/settings/accounts` で一覧表示され、サブアカウントのログインでベースのデータが見えること

### T2: 管理者名寄せ CLI（`full`）
- 仕様書: [specs/REQ-ADMIN-LINK/T2/SPEC.md](file:///home/shin5ok/repos/shiori/specs/REQ-ADMIN-LINK/T2/SPEC.md)
- 主なルール:
  - `R-01`〜`R-05`: 必須フラグ検証、`--dry-run` 透過、`link` / `unlink` / `list` の結果表示
  - `I-01`〜`I-02`: エラー時は非 0 終了、秘密情報・トークンハッシュを出力しない
  - `E-01`〜`E-04`: 不明アクション・不正メール・上限/競合エラー整形・タイムアウト/キャンセル
- 自動テスト: モックストアを使った単体テスト（外部通信なし）
- E2E 確認案: `--dry-run` 確認後に `link` → `list` → `unlink` → `list` を実行

### T3: アプリ層のログイン名寄せ解決拡張（`full`・案 B 選択時のみ）
- 仕様書: [specs/REQ-ADMIN-LINK/T3/SPEC.md](file:///home/shin5ok/repos/shiori/specs/REQ-ADMIN-LINK/T3/SPEC.md)
- 主なルール:
  - `R-01`〜`R-04`: 検証済みメールでの事前登録リンク自動適用、既存 `account_links` 優先、ベース/サブの ID 一致、許可リスト外のアプリ許可整合
  - `I-01`〜`I-03`: 未検証（空）メール無視、既存リンク保護、ベース表示名の上書き防止
  - `E-01`〜`E-03`: 空メールスキップ、不正予約データ拒否、Firestore エラー時 503
- 備考: 下記の質問 1 で「案 A（アプリ層変更なし）」を選んだ場合は T3 を計画から外します。

### T4: `Makefile` & ラッパースクリプト（`lite` / High Risk）
- 受け入れ条件:
  - `Makefile` の `help` と `.PHONY` に名寄せ用ターゲットが追加されること
  - `scripts/link-accounts.sh` が `common.sh` 読み込み・`FIRESTORE_EMULATOR_HOST` 解除のうえ `PROJECT_ID` 宛に `go run ./cmd/link-accounts` を呼ぶこと
  - `ARGS=--dry-run` 等を透過し、引数不足時は使い方を出して非 0 終了すること
  - 既存ターゲットを壊さないこと

---

## 4. 決めてほしいこと（5 問・中立）

### Q1. メールアドレスからアカウント ID（`loginID`）をどう解決するか？
現在 Firestore の `users` にはメールアドレスが保存されておらず、`account_links` は Google の `sub` のハッシュ（`loginID`）をキーにしています。

| 選択肢 | 概要 | メリット | デメリット |
|---|---|---|---|
| **A: 既存 DB（`sessions` / `api_tokens`）から解決（または ID 直接指定）** | アプリ本体（T3）を変更せず、CLI が直近のセッション等から `loginID` を探して `account_links` に書く | 変更範囲が最小（T3 不要）で、すぐ使える | 未ログインやセッション期限切れ（7日超）のアカウントはメール指定だけでは紐づけられない |
| **B: メール予約ドキュメントを追加し、次回ログイン時に確定** | CLI がメール単位で登録し、ログイン時（T3）に検証済みメールで `account_links` へ紐づける | 未ログイン・期限切れのアカウントでも事前に設定できる | アプリ層（T3）の修正と検証が必要 |
| **C: ログイン時に `users/{id}` へ `email` を保存する** | 今後の逆引きに備えて `users` にメールを保持する | 将来の運用・一覧表示がシンプルになる | 未ログインアカウントは対象外で、既存ユーザーも再ログインが必要 |

### Q2. 名寄せ前にサブアカウント側で保存していた既存ブックマークの扱いは？
| 選択肢 | メリット | デメリット |
|---|---|---|
| **A: 移行しない（現行仕様と同じ。名寄せ後はベースのデータを共有）** | 変更が少なく安全（破壊的更新なし） | サブ側で過去に保存した記事は見えなくなる |
| **B: サブ側の既存ブックマークをベースへ移行する** | 両方の過去データが 1 つにまとまる | 同一記事の重複・評価合計・タグ統合の設計と別 PR が必要 |

### Q3. `config.yaml` にない外部ドメインのアカウントを CLI で名寄せするとき、IAP のアクセス権はどうするか？
| 選択肢 | メリット | デメリット |
|---|---|---|
| **A: CLI は Firestore 書き込みのみ（外部アカウントは `config.yaml` や既存手順で管理）** | CLI に `roles/iap.admin` 等の権限が不要で安全・単純 | 外部ドメインを追加する際は別途 IAP 許可が必要 |
| **B: CLI から IAP ポリシー（`shiori-linked-accounts`）も更新する** | 1 コマンドでログイン許可まで完結する | 実行者に IAP 管理権限が必要で、影響範囲が広がる |

### Q4. 既に同じ `base` / `alias` ペアが登録済みのとき、再実行のふるまいは？
| 選択肢 | メリット | デメリット |
|---|---|---|
| **A: 「変更なし」として成功（終了コード 0）で返す** | スクリプト等で繰り返し実行しても安全（冪等） | 既登録だったことを見落とさないようログ表示が必要 |
| **B: エラーとして非 0 終了にする** | 重複操作を即座に検知できる | 自動再実行時に失敗扱いになる |

### Q5. `make` コマンドと引数の形は？
| 選択肢 | 例 | メリット | デメリット |
|---|---|---|---|
| **A: 既存 `migrate-titles` に合わせた単一ターゲット＋`ARGS`** | `make link-accounts ARGS="link --base a@x.com --alias b@y.jp --dry-run"` | リポジトリ既存の流儀（`ARGS=...`）と一致する | 毎回 `ARGS="..."` を書く必要がある |
| **B: 用途別ターゲット＋Make 変数** | `make link-accounts BASE=a@x.com ALIAS=b@y.jp` / `make unlink-accounts ALIAS=b@y.jp` / `make list-accounts` | 短く直感的に実行できる | `Makefile` のターゲットが 3 つ増える |

---

## 5. ビジネス部門への確認が必要な事項
- Q2（過去データの扱い）: サブアカウント側（例: `yyy@example.jp`）でこれまでに保存したブックマークを、名寄せ後にベース側へ統合して残す必要がありますか？それとも名寄せ後はベース側のデータだけが共有できればよいですか？
- 運用対象: 管理者 CLI で名寄せするアカウントに、`config.yaml` の許可ドメイン（`data-cloud.jp`, `55mp.com`, `uname.link`）以外の外部ドメイン（例: `@gmail.com` 等）も含まれますか？
