# 使い方ガイド

constellation の日常運用の手引き。概要と初期設定は [README](../README.md)、各コンポーネントの厳密な仕様は [contracts/](contracts/) を参照。

## 0. 前提

- バイナリ: `go build -o .constellation/bin/ ./cmd/...` で `cst / track / forge / know / runner` が入る
- 設定: `~/.constellation/config.json`(homes・repos・profiles・wip・terminal・serve)。検証は `cst config validate`、全体診断は `cst doctor`
- 対象リポジトリは `forge init` 済みであること(Change・レビュー・submit 規則を in-repo ref に格納)

## 1. 基本の一周(依頼 → 実装 → レビュー → 取り込み → 受入)

```
track new --kind request --title "..." --project <repo> --level A   # 起票(T-xxxxxx)
track edit T-xxxxxx --body -                                        # 契約(目的・受入条件・検証方法)を書く
cst approve T-xxxxxx                                                # 実行承認(draft → ready)
cst reconcile --once                                                # 照合表を1回評価: lease → run 起動 → track start/link
```

以後も進行は `cst reconcile --once` を回すだけでよい(serve 起動中は自動運転設定に従う)。照合表が状況に応じて実行する: verify 未実行の Change に `forge verify`、agent レビューの起動と結果記録、needs_fix の元エージェントへの追送(resume)、成果回収(collect → change new → link)、完了 Change の worktree 返却、収穫の分流起票。

- 判断待ちの確認: `cst inbox`(WebUI ではタスク管理の要対応バー)。全体像: `cst status` / `cst show <id>` / `cst explain <id>`
- 取り込み: submit 条件(下記 §2)が揃ったら `cst submit <repo>:CH-xxxxxx`。完了受入: `cst accept T-xxxxxx`
- blocked の解消: `cst resolve <run-id> --choice <n>`。再実行: `cst rerun <run-id> [--profile <p>]`
- Issue / Bug も同じ構造・同じ流れ(`track issue new` / `track bug new`、`--backlog` で注意を奪わず起票)

## 2. submit 規則(v3)とレビューループ

レベルごとに `{require ⊆ {human, operator, agent}, verify}` を repo config に持つ(既定: S=全員 / A=operator,agent / B=agent / C=なし。いずれも verify 必須)。**require の全 kind の pass+verify green で submit が通る**。

- 確認順序は **agent → operator → human**。下位が pass するまで上位の確認待ちは inbox に出ない。未充足の間の主導線は review 操作(`cst review <repo>:CH-x --verdict pass --by <名前> --kind operator` 等)
- agent レビューは照合表が自動起動する(require に agent を含む open Change)。needs_fix → 所見が元の実装エージェントへ追送され、新 patchset で再レビュー。上限 `agent_review_max_rounds`(既定 3)超過で「レビュー膠着」として inbox へ
- 規則の編集: WebUI リポジトリ管理 → 設定タブの 4×4 マトリクス、または `forge config set submit_rules '<JSON>'`

## 3. WebUI(cst serve)

`cst serve`(既定 127.0.0.1:9700)。領域: タスク管理(バックログ/ボード+詳細)・知識管理(エントリ/候補)・エージェント管理(run/プロファイル)・リポジトリ管理(change/worktree/設定)・ターミナル・設定。規約は [design-ui.md](design-ui.md)。

- ボードの完了カードは「確認」で非表示(端末間同期)。「すべて確認 (N)」で一括
- スマホからの利用: Tailscale Serve でプロキシ(`tailscale serve --bg 9700`)し、`serve.trusted_hosts` に ts.net ホスト名を設定。serve 自体は 127.0.0.1 バインドのまま
- Web ターミナル: `terminal.enabled` + `terminal.token` を設定(既定無効)。shells にオーケストレーター(claude)や PowerShell を登録できる([design-terminal.md](design-terminal.md))

## 4. 知識(store)

供給 4 経路([design-knowledge-v2.md](design-knowledge-v2.md)): ①`inject: always`(全文注入)②Request の knowledge 欄(`track new --knowledge` / `track knowledge T-x --add <name>`)③プロファイルの `knowledge_base` ④検索エンジン上位 K(契約全文をクエリに自動検索)。②〜④は目次+skill 配置のみ — 常に全文が要るものだけ always にする。

- エントリは `~/.constellation/store` に Agent Skills 形式(SKILL.md)。書式検査: `know lint`。検索の手動確認: `know search --query "..." --project <p>`
- run が何を注入されたかは run の manifest(経路・スコア・missing)で追跡できる

## 5. エージェント実行(runner)

- プロファイル(`~/.constellation/profiles/*.json`): adapter(claude / codex)・モデル・sandbox・MCP(know)・knowledge_base。project 固有プロファイルは共有より優先
- 手動起動: `runner start --profile <p> --input <契約md> --workspace <dir> --task <ref>`。追送: `runner resume <run-id> --input <md>`。tail: `runner tail <run-id>`
- worktree の貸与・返却は forge(`forge lease` / `forge return <dir>`)。エージェントの成果は `forge collect <dir>` で patchset 化

## 6. トラブルシュート

| 症状 | 見る場所 / 対処 |
|---|---|
| 全体の健全性 | `cst doctor`(config・各ドメイン・バイナリの read-only 診断) |
| serve が listen できない | 旧プロセスの port 占有 — PID を特定して停止(タスクマネージャ / `Get-CimInstance Win32_Process`) |
| ts.net 経由で 403 invalid_host | `serve.trusted_hosts` に該当ホスト名を追加して serve 再起動 |
| run が silent stall | claude の書込許可不足が典型 — プロファイルの permission_mode / allowed_tools を確認 |
| verify が稀に flake | 並行 codex 実行中の forge/runner テスト(git commit 失敗・status.json ロック)— 再 verify で解消 |
| golden テストが main でだけ落ちる | autocrlf 罠 — `.gitattributes` の eol=lf 対象を確認し再 smudge |
| blocked の review run | `cst resolve <run-id> --choice <n>`(結果の手動取り込みは所見を review-notes に保存して `forge change review` で記録) |
