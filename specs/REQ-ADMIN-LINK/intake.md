---
req_id: REQ-ADMIN-LINK
source_type: prompt
source_ref: user-chat-2026-12-26
---

# ビジネス仕様

## WHAT
別々のアカウント 例: `xxx@example.com`, `yyy@example.jp` を同一アカウントとして扱う名寄せ機能を、管理者のコマンドラインから設定できる。

## WHY
名寄せ機能が、現在は名寄せする側から名寄せされる側のアカウントにメールの案内を送って承認をとるようになっているが、これが動作していないため、管理者のコマンドから設定できるようにする。

## HOW
- CLI を叩くと、データベース（Firestore）へ直接書き込むことができる。
- `make` コマンドを使用する。

## 補足（本セッションでの事前調査結果）
- 既存の本番メール送信は Gmail API のドメイン全体の委任で `unauthorized_client`（HTTP 401）となり HTTP 503 になっていた。
- 別依頼で SendGrid 対応の未コミット変更が作業ツリーに存在している（本計画の実装とは分離して扱う）。
- 現行 Firestore の `users/{loginID}` には `email` が保存されておらず、`account_links/{loginID}` は Google `sub` のハッシュ（`loginID`）をドキュメント ID としている。`email` が保存されているのは `sessions`（期限付き）、`api_tokens`（発行済み時のみ）、`account_links`、`account_invites` のみ。
