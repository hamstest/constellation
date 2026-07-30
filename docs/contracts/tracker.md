# tracker 契約 v1.1

意図と観測の**唯一の作業台帳**。Request(T)・Issue(I)・Bug(B)の 3 kind を**完全に同一の構造・状態機械**で管理する(design-workitem-unification(ローカル設計記録)、2026-07-27 改訂 — Issue/Bug は forge から移管)。単体で「契約付き個人タスク管理」として完結する(git リポジトリもエージェントも不要)。他コンポーネントを知らない。

## データ

tracker home(git リポジトリ)配下 `requests/T-XXXXXX.md` / `issues/I-XXXXXX.md` / `bugs/B-XXXXXX.md`(ディレクトリは閲覧用の分類。スキーマは同一):

```markdown
---
id: T-000001
kind: request | issue | bug     # 由来の分類(request=人間起点、issue/bug=観測起点)。状態機械に影響しない
title: 依頼の短い名前
status: draft | ready | in_progress | done | cancelled
backlog: false
project: <任意の文字列ラベル>     # 任意 — repo 非紐づきの課題も置ける
level: S | A | B | C
knowledge: [worker-conduct]  # 任意。明示指定する知識エントリ名(不透明文字列 — 存在検証しない)
links:                    # 解釈しない文字列(tolerant reader)
  changes: ["repo:CH-0001"]
  runs: ["run-..."]
  issues: ["repo:I-0002"]
  parent: T-0000
  depends_on: [T-0002]
---
## 目的
## 受入条件
## 検証方法
```

- frontmatter は CLI 管理(直接編集しない)。本文セクションは人間・operator が編集する
- タイムスタンプは持たない。遷移時刻は git 履歴が正(コミットは CLI が操作単位で行う)
- 未知のフィールドは保持して無視する
- **採番**: kind 別のグローバル連番。新規発行はゼロ埋め **6 桁**(`T-000123`)。既存 4 桁 ID は有効のまま(リーダーは桁幅許容・採番は全幅横断の数値 max+1。2026-07-27 裁定)
- Issue/Bug も受入条件を書いて approve すれば Request と同一の流れで実行に進む(昇格・複製の概念はない)。観測の自動起票は `draft + backlog` で入り、注意を奪わない

## 状態

`draft →(approve)→ ready →(start)→ in_progress →(accept)→ done`、任意時点で `cancel`。`backlog` は draft の属性フラグであり状態ではない。approve は実行承認、accept は受入判断の記録である(誰がその動詞を呼べるかは constellation の権限表の関心事であり、tracker は関知しない)。

## CLI

- `track new [--kind request|issue|bug](既定 request) [--title] [--project] [--level] [--backlog] [--knowledge <name,...>]` — 起票(draft)。本文テンプレート(3 セクション)を生成。糖衣: `track issue new` / `track bug new`
- `track list` に `--kind` フィルタ。他の全動詞(approve/start/accept/cancel/link/edit/knowledge/show)は kind 共通
- `track knowledge <id> --add <name> | --remove <name>` — 明示指定知識の編集(供給経路 2 — [design-knowledge-v2.md](../design-knowledge-v2.md)。tracker は名前を不透明に保持するだけで store を知らない)
- `track approve <id>` / `track start <id>` / `track accept <id>` / `track cancel <id>` — 状態遷移(不正遷移は拒否)
- `track link <id> --change|--run|--issue|--parent|--depends-on <ref>` — 参照の追加(文字列として保存)
- `track edit <id>` — 本文の編集(エディタ起動または stdin)
- `track list [--status --project --backlog --json]` / `track show <id> [--json]`

## 不変条件

- 状態遷移はコマンド経由のみ。frontmatter の手編集は動作保証外
- links の参照先の存在検証はしない(宙ぶらりんの検出は上位の責務)

## 単体 e2e(完了条件)

他コンポーネントの無い環境で: new → approve → start → accept の一周、link と list/show の JSON 出力、不正遷移の拒否、git 履歴から遷移時刻が復元できること。
