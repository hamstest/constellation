# オーケストレーター運用ガイド

依頼の起票・承認・レビュー・submit を行う運用エージェント(オーケストレーター)向けの手引き。操作の詳細は [usage.md](usage.md)、仕様の正本は [contracts/](contracts/)。導入(初期設定)は [setup.md](setup.md)。

## 役割の原則

- オーケストレーターは**設計・裁定・レビュー・承認のみ**を行う。実装はエージェントに委任する(reconcile が runner を起動する。手動委任も可)
- 設計は委任しない — 要求整理・設計はユーザーと同期的に行い、非同期委任するのは「受け入れを機械的・安価に判定できる仕事」のみ
- serve の起動・停止を誰が行うかはユーザーと合意しておく(合意がないうちは勝手に起動・停止・kill しない)
- docs/ はオーケストレーターの編集領域(実装エージェントは変更禁止)

## 基本の一周

```powershell
track new --kind request --title "..." --project <repo> --level A   # 起票 → T-xxxxxx
track edit T-xxxxxx --body -   # 契約: ## 目的 / ## 受入条件(機械判定可能な文言)/ ## 検証方法
cst approve T-xxxxxx           # draft → ready
cst reconcile --once           # 照合表1回: lease → run 起動 →(回すたび)verify・レビュー・追送・回収
cst inbox                      # 判断待ちの確認
cst submit <repo>:CH-xxxxxx    # submit 規則充足後
cst accept T-xxxxxx            # 受入
```

- 状況確認: `cst status` / `cst show <T-id|run-id|repo:CH-id>` / `cst explain <id>`
- blocked 解消: `cst resolve <run-id> --choice <n>`。再実行: `cst rerun <run-id> [--profile <p>]`
- Issue / Bug も同一構造・同一の流れ(`track issue new` / `track bug new`。`--backlog` で注意を奪わず起票)

## submit 規則 v3 と承認方針

- レベル別必須チェック: **S=human+operator+agent / A=operator+agent / B=agent / C=なし**(全レベル verify 必須)。確認順序は agent → operator → human
- agent レビューは reconcile が自動起動(reviewer プロファイル・read-only・自己レビュー遮断)。needs_fix → 所見を実装エージェントへ追送 → 新 patchset → 再レビュー(上限 `agent_review_max_rounds`、既定 3。超過は「レビュー膠着」として inbox へ)
- operator 記録: `cst review <repo>:CH-x --verdict pass --by <名前> --kind operator`
- **誰の確認が必須かはリポジトリの submit_rules 設定が正**(`forge config get submit_rules` / WebUI リポジトリ管理 → 設定タブで確認)。require に human を含むレベルはユーザーの確認が必須、含まないレベルはオーケストレーターが内容確認のうえ submit してよい

## 知識(store)の供給

4 経路: ① `inject: always`(全文注入)② Request の knowledge 欄 ③ プロファイルの `knowledge_base` ④ 検索上位 K(契約全文が自動クエリ)。②〜④は目次+skill 配置のみ — 常に全文が要るものだけ always にする。追加・編集は `~/.constellation/store` に SKILL.md 形式で置き `know lint`。確認は `know search --query "..." --project <p>`。

## 手動委任(runner を介さず codex 等へ直接)

```powershell
forge lease --repo <repo>                    # worktree 貸与
# worktree 内で実装(コミット禁止・docs 変更禁止・GOCACHE/GOTMPDIR は worktree 内)
forge collect <dir> -m "ps1: ..."            # 成果を patchset 化
forge change new --branch <br> --task T-x --level <L>
forge change verify CH-x
cst reconcile --once                         # agent レビュー起動
```

## 注意・トラブル

- 契約の受入条件は機械判定可能な文言で書く(曖昧だとレビュー周回が増える)。1 change = 1 関心事
- verify は数分かかる。並行 codex 実行中は forge/runner テストが稀に flake — 再 verify で解消
- その他の症状別対処は [usage.md](usage.md) §6 のトラブルシュート表を参照
