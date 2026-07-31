# Constellation

AI エージェントに作業を委任して進めるための個人用タスク管理・開発基盤(v2.0)。人間は判断者(ゲート)、エージェントは作業者かつ CLI 経由の操作者。単体でも使える基底ツール群(tracker / forge / store)と実行装置(runner)を conductor(cst)が束ね、フロントエンド(CLI / WebUI / MCP)は交換可能な投影とする。

**依頼を起票 → エージェントが実装 → 自動レビューで往復 → 人間/オーケストレーターが取り込みを承認**、の一周を照合表(reconcile)が自動で回す。

## コンポーネント

| バイナリ | 役割 |
|---|---|
| `track` | 契約付き依頼(Request / Issue / Bug — 共通構造・6 桁採番)の台帳・状態・リンク・backlog |
| `forge` | git の PR 拡張: Change・patchset・レビュー記録・submit 規則・worktree 貸与を in-repo ref に格納(サーバレス) |
| `know` | 知識の保管(Agent Skills 形式)・検索エンジン・lint・MCP シム |
| `runner` | エージェント実行装置: プロファイル(claude / codex)・入力合成・知識注入・プロセス管理・記録・resume |
| `cst` | conductor: ドメイン横断の読み(inbox / status / explain)・承認動詞・照合表(reconcile)・serve(HTTP API+WebUI) |

基底 3 ツール(track / forge / know)は互いを知らず単体完結。cst だけがドメイン横断する(依存は一方向 DAG)。

## クイックスタート

clone 後の初期セットアップは、対話モードのエージェントに `@docs/setup.md` を渡して実行させる(ビルド・config・プロファイル・forge init・動作確認までを対話で完遂する)。手動で行う場合:

```
# ビルド(Go 1.26)
go build -o .constellation/bin/ ./cmd/...

# 設定: ~/.constellation/config.json(repos・profiles・wip 等)を用意し、
# 対象リポジトリで forge init。検証:
cst config validate && cst doctor

# 一周
track new --kind request --title "..." --project <repo> --level A
track edit T-xxxxxx --body -      # 契約(目的・受入条件・検証方法)
cst approve T-xxxxxx              # 実行承認
cst reconcile --once              # 照合表: lease → run 起動 →(以後も回すたび)verify・レビュー・回収
cst inbox                         # 判断待ちの確認
cst submit <repo>:CH-xxxxxx       # 取り込み(submit 規則充足後)
cst accept T-xxxxxx               # 受入

# WebUI
cst serve                         # http://127.0.0.1:9700(スマホは Tailscale Serve 経由)
```

詳細な操作は [docs/usage.md](docs/usage.md)。

## 設計の要点

- **設計は委任しない** — 要求整理・設計は対話エージェントと同期的に行う。非同期委任するのは「受け入れを機械的・安価に判定できる仕事」のみ
- **同一端末・サーバレス** — forge は git の PR 拡張(Change・レビューを in-repo ref に格納)。ホスティング・同期・認証は存在しない
- **依存は一方向 DAG のみ** — 「単体で機能し、接続すると便利」。フロントエンドはロジックゼロの投影
- **保護水準(S/A/B/C)による較正** — submit 規則 v3(4×4 必須チェック): レベルごとに require ⊆ {human, operator, agent}+verify。確認は agent → operator → human の順。既定: S=全員 / A=operator,agent / B=agent / C=verify のみ
- **自動レビューループ** — open Change に read-only の agent レビューを自動起動し、needs_fix の所見は元の実装エージェントへ追送(resume)して新 patchset で再レビュー

## ドキュメント

現行仕様:

- [docs/setup.md](docs/setup.md) — 初期セットアップ手順書(clone 後、`@docs/setup.md` としてエージェントに渡して実行させる)
- [docs/orchestrator.md](docs/orchestrator.md) — オーケストレーター運用ガイド
- [docs/requirements.md](docs/requirements.md) — 要求定義(課題・設計原則・作らないもの)
- [docs/architecture.md](docs/architecture.md) — アーキテクチャ(コンポーネント・依存 DAG・権限表・相互運用規約)
- [docs/contracts/](docs/contracts/) — コンポーネント契約(tracker / forge / store / runner / constellation)— **規範の正本**
- [docs/usage.md](docs/usage.md) — 使い方ガイド(日常運用・トラブルシュート)
