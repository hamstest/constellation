# runner 契約 v1.0(C0)

エージェント実行装置。契約(入力)と workspace を受け取り、モデル CLI を起動・監視・記録・回収する。依存は store への一方向ソフト依存のみ(不在なら注入なしで劣化動作)。tracker・forge には触れない — worktree の貸与や Change の作成は上位(constellation または人間)が run の前後に行う。単体では cwd+プロンプトファイルで実行ラッパーとして完結する。

## 実行プロファイル(データ。共有=`profiles/<name>.json`、project 固有=`profiles/<project>/<name>.json`。解決は project 固有→共有の順。JSON — YAML は必要が実証されたら)

- `adapter`: claude | codex(拡張可)。モデル CLI ごとの起動・記録変換はアダプタ層に局所化する
- `model` / `effort` / sandbox・権限設定 — **書込禁止パス**を含む(テストパスへの書込禁止で「検証は委任側所有」を権限で強制する。requirements §2-2)
- `env_allowlist` — 環境変数の受け渡し制御(秘密情報の遮断)
- `mcp_servers`: 汎用配線(コマンド+引数の列)。`know mcp` もここに書けるが、runner は store を特別扱いしない
- `knowledge`: `know select` への基本引数(store の場所等)。指定時のみ store を呼ぶ(store 不在は警告+注入なし)
- `knowledge_base`: 基礎知識のエントリ名の列(供給経路 3 — [design-knowledge-v2.md](../design-knowledge-v2.md)。旧ロール別基礎知識の後継。select へ `--base` として渡る)
- `output_contract`: REPORT セクション構成。既定: `要約 / 判断と理由 / 受入条件との対応 / 次への注意 / 発見した問題 / 発見したバグ`

worker に constellation の operator ツールを配線しないことは、プロファイルの `mcp_servers` / 権限設定で保証する(権限表は architecture §3)。

## CLI

- `run start --profile <p> --input <契約md> [--project <label>] [--knowledge <name,...>] [--workspace <dir>] [--task <opaque>]` — knowledge(プロファイル)設定時、know select へ呼び出し時引数を自動合成する: `--project`(依頼の project)・`--query-file <契約>`(契約全文がクエリ — 供給経路 4)・`--designate`(--knowledge の複写 — 経路 2)・`--base`(profile.knowledge_base — 経路 3)。プロファイルは実行者のみを定義し、project・クエリ・明示指定を焼き込まない。入力合成(契約+知識+出力契約の指示)→ detach 起動。pidfile を記録し、Windows は Job Object、Unix はプロセスグループで子孫を束ねる
- `run resume <run-id> --input <追送>` — session id によるセッション再開(手続き的な追送はラウンドを消費しない)
- `run cancel <run-id>` — 子孫プロセスまで確実に停止
- `run list [--json]` / `run show <run-id> [--json]` / `run tail <run-id>`
- 同時実行上限は設定値。超過は起動拒否(キューは持たない — スケジューリングは上位の責務)

## 記録 `runs/<run-id>/`

- `manifest.json` — プロファイル・実コマンドライン・契約ハッシュ・task 参照(不透明)・知識(store コミット SHA+選択エントリ列)・session id。**run が「何を知らされて走ったか」の完全な再現情報**
- `input.md` / `output.jsonl`(モデル CLI のストリーム。usage を含む)/ `stderr.log` / `mcp.jsonl`
- `sections.json` — 出力契約セクションの抽出結果(構造化 JSON)。**抽出まで**が runner の責務で、分流状態は持たない(分流は constellation)。抽出元は優先順に workspace の `.constellation/result.json` → 最終メッセージの ```json result フェンス → Markdown 見出し(互換)。採用経路は manifest に `result_source` として記録(design-round-b2(ローカル設計記録))
- `status`: running | succeeded | failed | blocked | cancelled | **invalid_output**(構造出力が schema 不正かつ見出し抽出も全欠落 — 2026-07-27 追加)。blocked には理由と解決の選択肢(2〜3+推奨)を含める — 出力契約でエージェントに要求する

## アダプタ実測ノウハウ(旧 akasha-system から移植)

- codex: MCP 呼び出しは `-c mcp_servers.<name>.default_tools_approval_mode="approve"` が必須(`auto` は自動承認ではない。`approval_policy=never` 単独も不可)
- claude headless(`-p`): MCP ツールは `--allowedTools` の明示が必要
- 実行ファイル・ログのパスに空白がある場合の hook 系省略規則

## e2e(完了条件・2 モード)

- store 無し: プロンプトファイルで起動 → 記録 → sections 抽出 → cancel でプロセス残留なし(実測)
- store あり: manifest に知識コミット+エントリ列が記録され、MCP 経由の get_entry が動作すること。書込禁止パスへの書き込みが拒否されること
