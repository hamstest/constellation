# store 契約 v1.0(C0)

知識の保管と決定的選択。単体で「任意のエージェント起動への知識注入」に使える。他コンポーネントを知らない。

旧 akasha からの主な変更: role 別供給を廃し(role は解体済み — requirements §2-13)、選択は供給 4 経路(always / 明示指定 / 基礎指定 / 自動検索 — [design-knowledge-v2.md](../design-knowledge-v2.md)、2026-07-27 改訂)で行う。survey / notes / Stop hook は廃止(還流は収穫セクションと知識リポジトリへの通常の変更で行う)。MCP は search / get の 2 ツールのみの薄いシムとして残す(実測で価値が確認されたのは「観測の保証」と「サンドボックス外からの skill 配置」の 2 点)。

## データ(知識リポジトリ=git)

`entries/<name>/SKILL.md`(+添付ファイル。**Agent Skills 準拠** — 2026-07-26 改訂・I-0024。frontmatter は Agent Skills の name / description に独自キー kind / scope / inject / tags を同居させる。保管形式=配布形式であり、配置時の変換は行わない):

```markdown
---
name: <一意名>
kind: context | skill | policy | template
scope: global | project:<label>
inject: always        # 任意。省略時は検索プール
tags: [...]
description: <選択・ヒント表示に使う 1 行>
---
本文
```

- `kind`: context=視座・前提知識、skill=手順(ディレクトリ配置対応)、policy=規範(保護水準基準等)、template=書式(契約テンプレート等)
- `inject`: `always`(起動時全文注入)のみ。**全文注入の唯一の機構**であり、省略したエントリはすべて検索可能プール(明示指定・基礎指定・自動検索で目次+配置として届き、実行中は MCP で到達)。旧語彙 `hint` / `on-demand` は廃止済みで、lint・読み取り系とも**エラー**(2026-07-29 R1 で移行期間終了)。tags / description は検索品質のためのメタデータ(検索空振りの実測をもとに改善する対象)

## CLI

- `know select [--project <label>] [--tags ...] [--query-file <md> | --query <text>] [--designate <name,...>] [--base <name,...>] [--limit <K>] [--explain] [--json]` — 注入マニフェストを出力: `{store_commit, entries: [{name, kind, inject, mode, source, score?, path, description}], missing: [...]}`。供給 4 経路の統合点: always(scope 適合の全件・mode=full)+ designate(明示指定・source=request)+ base(基礎指定・source=profile)+ 検索上位 K 件(score>0・既定 8・source=search)。採点は BM25 系レキシカル(単語+文字 bigram・同一コミット全エントリからの IDF・フィールド重み name+tags×3 / description×2 / 本文×1)。指定名の不在は警告+missing 記録(run を止めない)。**同一コミット+同一引数 → 同一出力の純関数**(時刻・乱数を使わない)。`--explain` は寄与上位語を付す
- `know search <q> [--project <label>]` / `know get <name>` — 検索・本文取得。search は select と同一スコアラーで score > 0 のみ列挙。`--project` は scope を global+該当 project に絞る。MCP と同一ロジック・同一出力・同一ログ形式(`--log <jsonl>` 任意)
- `know lint` — frontmatter 形式・name 一意性・参照整合・inject 語彙(旧値 hint / on-demand はエラー)の検査
- `know mcp --log <file> [--skills-dir <abs>] [--project <label>]` — stdio MCP シム。ツールは `search_knowledge` / `get_entry` の 2 つのみ。search_knowledge は `--project` の絞り込みを継承。`get_entry` は skill の遅延配置(`--skills-dir` への展開と `placed` 記録)に対応。呼び出しは `--log` へ逐次記録

## 変更運用

直接編集+`know lint`+git commit で単体完結する。知識リポジトリを forge に登録すればレビュー経由の運用「もできる」が、store はそれを関知しない(store 側にコードは無い)。

## 単体 e2e(完了条件)

空環境で: entry 作成 → lint → select の決定性(同一入力 2 回で同一出力、コミットを進めると出力が変わる)・4 経路の統合(always 全件・designate/base の合流と missing・検索上位 K)→ MCP 経由の search/get が CLI と一致 → 遅延配置と placed 記録。
