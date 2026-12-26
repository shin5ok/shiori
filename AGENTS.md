# Repository Guidelines

## Project Structure & Module Organization

- `cmd/server/`: process startup, dependency wiring, and graceful shutdown.
- `internal/app/`: chi routes, OAuth/OIDC, CSRF, handlers, and summary jobs.
- `internal/content/`: safe URL fetching, article extraction, Chromium fallback, and Vertex AI Gemini calls.
- `internal/store/`: Firestore models, transactions, sessions, quotas, and job leases.
- `internal/web/`: embedded templates, CSS, and JavaScript.
- `scripts/`: local development, Google Cloud setup, secrets, indexes, and deployment.
- `docs/superpowers/`: design notes and implementation plans.

Keep tests beside the code they cover as `*_test.go` files.

## Build, Test, and Development Commands

- `make emulator`: start the Firestore Emulator.
- `make dev`: load `.env` and run the service on localhost.
- `make test`: run unit tests with the race detector.
- `make test-integration`: run Firestore integration tests against the active emulator.
- `make fmt` / `make vet`: format and statically analyze Go packages.
- `make build`: create the static `bin/server` binary.
- `make preview`: serve sample UI data on port 8090.

Run `make test vet build` before submitting substantial changes.

## Coding Style & Naming Conventions

Use `gofmt` through `make fmt`. Follow idiomatic Go naming: exported identifiers use `PascalCase`; unexported identifiers use `camelCase`. Keep packages focused on existing responsibilities and prefer small interfaces at boundaries. Handle errors explicitly and wrap dependency errors with useful context. Preserve security checks around URL fetching, authentication, CSRF, escaping, and job ownership.

## Testing Guidelines

Use Go's `testing` package. Name tests `TestBehavior` and use table-driven subtests for related cases. Add regression tests for fixes and boundary tests for authentication, validation, quotas, transactions, and SSRF protections. Do not depend on live websites, Vertex AI, or production credentials; use local HTTP fixtures, stubs, and the Firestore Emulator.

## Commit & Pull Request Guidelines

History is too small to establish a strict convention. Use a short imperative subject, such as `Use ADC for Vertex AI authentication`, and keep commits focused. Pull requests should explain behavior, risks, configuration or IAM impact, and verification commands. Link relevant issues and include desktop and mobile screenshots for UI changes.

## Security & Configuration

Copy `.env.example` to `.env`, but never commit credentials. Gemini uses Vertex AI with Application Default Credentials, not API keys; locally run `gcloud auth application-default login`. Treat fetched article content as untrusted input. Do not weaken SSRF restrictions or expose Firestore directly to browsers.

<!-- loop-engineering:start -->
# Loop Engineering 開発ルール（AGENTS.md テンプレート）

`SPEC.md` と `plans/<KEY>.json` を唯一の正（Single Source of Truth）とし、以下の手順・安全境界を厳守すること。

## 基本制約
- **推測禁止**: `SPEC.md` にない仕様を勝手に補完せず、未確定事項は **必須①** のレビューで確定する。
- **PR 分割ルール**: Backlog Issue は目安 2〜5 PR に分割し、`./scripts/validate_plan.sh` を通過させる（1 PR = 1〜5 ファイル・並列 `scope` 非重複・`full`/`lite` 判定）。
- **ID 紐付け**: テスト名には `SPEC.md` のルール ID（`R-01`, `I-01`, `E-01` 等）を含め、`scripts/summarize_evidence.py` で機械照合する。
- **2 段階テストロック**:
  1. Phase A（Test Author）でテストのみを作成し、実装前に失敗（Red）を確認してコミット固定する。
  2. Phase B（Implementer）ではテストファイル・テスト設定ファイルの編集を厳禁とする。テスト側の誤りを見つけた場合は編集せず `BLOCKED.md` に理由を書いて停止する（**例外A**）。
- **簡潔な日本語コメント**: 主要な処理・スクリプトには目的と役割が分かる日本語コメントを付ける。

## 高リスク操作の分離（人間承認必須）
- 以下のパスを含む変更は必ず `risk: "high"`, `auto_merge: false` に分離する：
  - `migrations/`, `scripts/`, `auth/`, `billing/`, `terraform/`, `k8s/`
  - `.github/`, `cloudbuild/`, `AGENTS.md`, `SPEC.md`, `specs/`, `CODEOWNERS`
  - テスト設定：`conftest.py`, `pyproject.toml`, `pytest.ini`, `go.mod`, `.golangci.yml`, `package.json`, `tsconfig.json`, `vitest/jest/playwright.config.*`, `Makefile`
- **既存テストファイルの変更（`M`/`R`）** は自動で `risk: "high"`（人間承認必須）に昇格する。通常 PR では新規テスト追加（`A`）のみ行う。
- **DB 変更の Expand & Contract 原則**: 破壊的変更（`DROP` / `TRUNCATE`）とアプリ変更を 1 PR に混ぜない。必ず `Expand（互換追加）→ Backfill → Switch（Feature Flag）→ Contract（後日削除）` に分割し、`up → down → up` 検証を含める。
<!-- loop-engineering:end -->
