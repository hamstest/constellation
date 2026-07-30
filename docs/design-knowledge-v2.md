# 知識供給の再設計 v2: 供給 4 経路と検索エンジン化(2026-07-27 裁定)

契約への反映: [contracts/store.md](contracts/store.md) / [contracts/runner.md](contracts/runner.md) / [contracts/tracker.md](contracts/tracker.md)。旧方式の設計は design-c3 §決定的選択(ローカル設計記録)(本文書が置き換える)。

## 背景(なぜ見直したか)

1. **休眠の発見**: 旧設計の `know select --query` は「誰かがクエリを書く」前提だったが、実運用でクエリを渡す主体が存在せず(cst もプロファイルも渡さない)、hint 層と skill 起動前配置が一度も発動していなかった(I-0035)
2. **inject: hint の本来機能の確認(ユーザー裁定)**: hint は (a) ユーザー/オーケストレーターが特定の知識を明示指定する層、(b) ロールごとの基礎知識、として設計されたものだった。v2 でロールが解体され依頼に知識指定欄がないため、両機能とも受け皿を失っていた
3. **大規模前提**: 本プロジェクトは今後大量のコンテキスト・スキルの管理を想定する。起票時の手動選択を前提にせず、エージェントの自動的な改善(収穫 → 選択 → 実測 → 改善)が閉ループで回る設計にする

## 裁定の要点

- **知識がタスクに届く経路は 4 つ**(下表)。hint / on-demand というエントリ側の静的属性は廃止し、「必要(提示される)か/使うかもしれない(検索で到達できる)か」は**タスクごとの動的な出力**とする
- **全文注入の機構は `inject: always` ただ一つ**(2026-07-27 ユーザー裁定)。経路 2/3/4 は目次+skill 配置のみ。全文で効かせたい知識は always にする(scope との組み合わせで project/文脈限定可)。注入の重さの判断は知識の管理側に一元化される
- **クエリは契約そのもの**: 人間にも conductor にもクエリを書かせない。runner が `--input` の契約全文をクエリ源として know に自動投入する — 「タスクの内容で store を検索する」の文字通りの実装。これで休眠は構造的に再発しない
- **決定性の不変条件**: 選択は (store_commit, 入力引数) の純関数。将来のランキング学習・リンクグラフも「store へのコミット」として版管理し、manifest の完全再現性(runner 契約)を壊さない

## 供給 4 経路

| # | 経路 | 決定者 | 注入形式 | manifest の source |
|---|------|--------|----------|--------------------|
| 1 | always | store(知識作成時の `inject: always`) | **全文**(frontmatter 除去・store_commit 固定) | `always` |
| 2 | 明示指定 | ユーザー/オーケストレーター(Request の `knowledge` 欄) | 目次+skill 配置 | `request` |
| 3 | 基礎指定 | プロファイル(`knowledge_base` 欄) | 目次+skill 配置 | `profile` |
| 4 | 自動検索 | 検索エンジン(契約クエリの上位 K 件) | 目次+skill 配置 | `search`(score 付き) |

- 経路 3 はロール解体後の「ロール別基礎知識」の後継。profile は実行者定義であり、旧 roles.yaml と違い**推測でなく宣言**なので知識混入問題は再発しない
- 統合: 名前で重複排除(優先度 always > request > profile > search)。並び順は経路順、経路内は name 辞書順(search のみスコア降順)
- 指定名が store に無い場合は警告して続行し、manifest に missing として記録する(知識はソフト依存 — run を止めない)
- 実行中の到達経路として MCP `search_knowledge` / `get_entry` は従来どおり(全プールが対象。skill は遅延配置)

## 検索エンジン(ローカル検索エンジンとしての設計)

ランキングは 3 信号の合成に向けて段階導入する。**score = 関連度(レキシカル)× 権威度(リンク)× 有用度(採用実測)**。各信号の寄与は manifest に記録し「なぜ選ばれたか」を常に追跡できるようにする。

### 信号 1: 関連度 — BM25 系レキシカル(段階 1・今回実装)

- トークン: 単語(英数の連なり・小文字化)+文字 bigram(和文対応)— 従来方式を踏襲
- IDF: 同一 store コミットの全エントリから計算(頻出語は自動的に軽くなる)。時刻・乱数なし
- フィールド重み: name+tags ×3 / description ×2 / 本文 ×1(従来は本文を見ておらず、本文にしか無い知識が検索不能だった)
- 契約全文という「長いクエリ」前提: クエリ側トークンは集合化(重複を数えない)し、IDF が頻出語の支配を抑える
- 選択枠: score > 0 の上位 K 件(既定 8。`--limit` で実行者が調整可)
- `--explain` で各エントリの寄与上位語を出力。search 側(`know search`)も同一スコアラーに乗せ、score 0 は列挙しない

### 信号 2: 有用度 — 採用実測ランキング(段階 2・I-0036)

- データ: manifest(何が提示されたか)× mcp.jsonl(何が実際に取得されたか)× Change 結果(その run は成功したか)
- **統計は生ログを読まず、集計ジョブ(cst metrics 拡張)が stats ファイルとして store にコミットする**。スコアは純関数のまま・ランキング更新は履歴に残り巻き戻せる
- 新規エントリには中立事前値(統計不足での永久沈没を防ぐ)
- 検索空振りクエリの記録は「書くべき知識の需要リスト」として curator(I-0034)の入力になる

### 信号 3: 権威度 — 知識間リンク(段階 3・I-0037)

- エントリに `related: [name...]` を定義可能にし、本文中の参照も抽出してリンクグラフを作る
- 静的権威度(被参照の多い基礎知識を事前確率で優遇)+クエリ時の関連引き込み(上位ヒットが参照する前提知識を候補に連鎖)

### 段階 4(条件付き): 埋め込みハイブリッド

今は入れない。クエリが契約全文でありレキシカルの語彙ミスマッチが小さいこと、モデル依存が決定性・再現性(manifest = 完全な再現情報)と衝突することが理由。I-0026 の帰属実測で「字面一致で拾えない取り逃し」が定量的に示されたら、モデル固定+ベクトル索引の store コミットで決定性を回復する形のランク融合として再検討する。

### 性能

select は run 起動時のみの全エントリ走査で開始する。数千エントリで遅くなったら store_commit をキーとする索引キャッシュを足す(実測前に作らない)。

## インターフェイス変更(段階 1)

### store(`know`)

- frontmatter `inject`: 語彙は `always` のみ。**省略時は検索プール**(旧 on-demand 相当)。旧値 `hint` / `on-demand` はエラー(移行期間は 2026-07-29 R1 で終了 — design-refactor-r1(ローカル設計記録))
- `know select [--project <label>] [--tags ...] [--query-file <md> | --query <text>] [--designate <name,...>] [--base <name,...>] [--limit <K>] [--explain] [--json]`
  - 出力: `{store_commit, entries: [{name, kind, inject, mode, source, score?, path, description}], missing: [name...]}`。mode は `full`(always のみ)| `hint`
- `know search <q> [--project <label>]` — 同一スコアラー。score > 0 のみ。`--project` は scope を global+該当 project に絞る
- `know mcp --log <file> [--skills-dir <abs>] [--project <label>]` — search_knowledge が --project を継承
- `know lint` — inject 語彙検査(旧値はエラー — R1 以降)。related は段階 3 まで無視(保持はする)

### runner

- profile に `knowledge_base: [name...]` を追加(経路 3)。`knowledge` は従来どおり know select への基本引数(store の場所等)
- `run start --knowledge <name,...>` を追加(経路 2 の受け口。cst が Request から複写)
- `knowledge` 非 null のとき、select 呼び出しに **`--query-file <契約>` を自動付与**(--project 同様の呼び出し時引数)。--designate / --base も同様に自動合成
- 注入・配置は従来実装のまま機能する(mode=full → 全文、目次行、kind=skill → 起動前ネイティブ配置。配置は経路を問わず manifest 中の全 skill が対象)

### tracker

- Request frontmatter に `knowledge: [name...]`(任意)。links 同様の**不透明文字列列**(tracker は store を知らない・存在検証しない)
- CLI: `track new [--knowledge <name,...>]` / `track knowledge <id> --add <name> | --remove <name>`

### constellation(cst)

- 照合表 行 1: 契約整形後の `run start` に `--knowledge <Request.knowledge>` を複写(--project 同様)
- WebUI 知識画面: 注入プレビューは新 select(契約テキスト貼付+project)を叩き、source / score / missing を表示。検索ボックスは search と同一スコアラー

## 移行

1. 既存 43 エントリ: `inject: hint` / `inject: on-demand` の行を削除(機械変換)。always 4 件は不変
2. プロファイル: `knowledge_base` は初期空。旧 hint 12 件をどの profile の基礎に置くか(または放置して検索に委ねるか)は移行時に一覧を出して個別裁定
3. know MCP 配線に `"--project", "{project}"` を追加(dev / codex-*)

## Agent Skills 公式準拠(2026-07-28 追補・T-000008)

公式仕様(platform.claude.com の Agent Skills Overview / Best Practices)への準拠方針:

- **name**: 小文字英数+ハイフンのみ・64 字以内・予約語(anthropic/claude)なし。既存名の改名は参照(knowledge_base・Request knowledge)を壊すため、違反がある場合のみ報告の上で実施
- **description**: 1024 字以内・XML タグなし・**三人称で「何をするか」+「いつ使うか(トリガー語を含む)」の両方を書く**(公式の発火判定と、本システムの検索エンジン(name+tags×3 / description×2 の重み)の双方に効く)。「〜を支援」のような曖昧表現は禁止
- **本文**: 500 行以内を目安。超える場合は添付ファイルへ分割(参照は 1 階層まで・前向きスラッシュ・添付名は内容が分かる名前)
- **独自フィールド**(kind / scope / inject / tags): 公式仕様外だが know の運用に必須のため維持(配置先の Claude Code は未知フィールドを無視する)。公式 2 フィールドの制約は know lint で強制する
- `know lint` 追加検査: name 形式・description 非空/上限/XML タグ・本文行数(警告)

既存 43 エントリの description を上記形式へ書き直す(意味・本文は変えない。descriptionの改善は検索品質改善そのものでもある)。

## 帰属集計(I-0026)との接続

manifest の source / score により経路別の採用率が直接測れる: 「明示指定は使われるが検索選出は使われない」「always が一度も参照されない」等。検索エンジンの改善(信号 2 の導入判断・K の調整・段階 4 の要否)はすべてこの実測を根拠に行う。
