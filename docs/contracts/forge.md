# forge 契約 v1.0(C0)

git リポジトリに Change / レビュー / submit を加えるサーバレス拡張(Issue/Bug は 2026-07-27 に tracker へ一元化 — design-workitem-unification(ローカル設計記録))。すべての状態を対象リポジトリ内(`refs/constellation/*`)に持ち、単体で人間だけのレビューフロー管理にも使える。他コンポーネントを知らない。

参照実装: Gerrit(Change / patchset / submit 規則の概念と ref 規約)、git-bug / git-appraise(in-repo 格納)。**分散同期の設計は借りない**(同一端末前提。ホスティング・認証・プロトコル配信・fork・コードブラウジング UI は作らない)。

## ref 名前空間(すべて対象リポジトリ内)

```
refs/constellation/config              # repo 設定(verify / setup コマンド・回収除外パス・submit 規則)
refs/constellation/changes/<n>/meta    # Change メタデータ(blob を commit で版管理)
refs/constellation/changes/<n>/ps/<k>  # patchset: レビュー提出時点のブランチ先端スナップショット
refs/constellation/issues/<n>          # (凍結レガシー — 2026-07-27 移管前の Issue。新規作成なし)
refs/constellation/bugs/<n>            # (同上)
```

- メタデータの更新は commit として積む(履歴とタイムスタンプは git が持つ。独自のロック機構は不要 — ref 更新の原子性に委ねる)
- patchset ref により、ブランチがその後 rebase・修正されても各ラウンドの diff は不変で残る
- `git push --mirror` するだけで Change・レビューごと任意のリモートへバックアップできる

## Change メタデータ

`id / title / branch / status(open | merged | abandoned) / level(S/A/B/C。作成時に複写、以後不変)/ task(不透明文字列)/ reviews[](対象 ps・レビュア名・kind(human | operator | agent)・verdict・所見参照)/ verify[](対象 ps・コマンド・結果)/ merged_commit`

## CLI(対象リポジトリは cwd または `-C <path>`)

- `forge init` — config ref の作成
- `forge lease [--branch <b>]` / `forge return <worktree>` — `.constellation/worktrees/` への worktree 貸与・返却。config の `setup` が設定されていれば worktree 作成後に一度実行し(タイムアウト 10 分)、失敗時は worktree を除去して lease 自体を失敗させる(I-0027: venv 型プロジェクトの自己完結)
- `forge collect <worktree>` — エージェント commit の回収(soft reset で 1 コミット化・config の除外パス適用)
- `forge change new --branch <b> [--task <str>] [--level S|A|B|C]` — Change 起票+ps/1 固定
- `forge change show / list / diff [--ps k] [--json]`
- `forge change review <id> --verdict <v> --by <name> [--kind human|operator|agent] [--notes <file>]` — レビュー記録(kind 既定 human。旧記録は human とみなす)。ブランチが進んでいれば新 patchset を固定
- `forge change verify <id>` — config の verify コマンドを **patchset の tree** で実行し、結果を meta に記録。verify レコードは「その ps が green」の証明である(C 級 auto-submit の唯一の根拠)ため、貸与 worktree の再利用は clean かつ HEAD=ps 先端の場合のみ。それ以外は一時 detached worktree で実行する
- `forge change submit <id>` — submit 規則評価 → 前提検査(verify green・コンフリクト無し・主 checkout clean)→ default_branch へ `--no-ff` マージ → merged。不成立は理由付き拒否(保留であってエラーではない)
- `forge change abandon <id>`
- Issue/Bug のサブコマンドは**廃止**(2026-07-27・design-workitem-unification(ローカル設計記録) — work item は tracker へ一元化。既存の refs/constellation/{issues,bugs}/* は凍結残置)。Change の新規採番はゼロ埋め 6 桁(`CH-000034`。既存 4 桁は有効・幅許容)

## submit 規則(config 内のデータ)

保護水準 → 必要条件の表。形式は v3(`{require, verify}` — [design-submit-rules-v3.md](../design-submit-rules-v3.md))**のみ**: (verify=true なら現行 ps の verify green)∧ require の**全 kind** に現行 ps の pass。既定: `S` = require[human, operator, agent]、`A` = require[operator, agent]、`B` = require[agent]、`C` = require[](いずれも verify=true)。pass の記録順序は問わない(agent → operator → human の確認順序は cst 側の演出責務)。旧形式(`review_kinds` / `human_review` / v2 の `final` / `checks`)は**キーが存在する時点で(null でも)エラー**とし、`forge config set submit_rules` での移行を案内する(旧形式互換読みは 2026-07-29 の R1 および v3 裁定で終了)。判定はレビュー記録の kind を見る。**forge は自分の meta 内のデータだけで判定する**(tracker 等を参照しない。level は Change 作成時に呼び出し側が複写する)。

## 不変条件

- default_branch への merge は submit 経由のみ。主 checkout には書き込まない(dirty なら保留)
- task / 未知フィールドは不透明文字列として保存(解釈しない)
- テスト等の保護パス制御は forge の責務ではない(作業時の書込権限=runner、レビュー水準=submit 規則)

## 単体 e2e(完了条件)

他コンポーネントの無い環境の実リポジトリで: init → lease →(手で編集・commit)→ collect → change new → review → verify → submit → merged の一周。dirty 時の保留、verify fail 時の拒否、abandon、patchset 履歴が rebase 後も不変であること。
