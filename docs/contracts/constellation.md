# constellation(conductor)契約 v1.0(C0)

ドメイン横断の読み書きが許される唯一のコンポーネント。CLI 中核+serve(任意)で構成し、フロントエンド(ターミナル / operator SKILL・MCP / WebUI)は同一動詞の投影としてロジックを持たない。tracker / forge / runner へ一方向に依存する(基底の欠如は tolerant に扱う)。

## 読み

- `cst inbox [--json]` — 判断待ちの導出: 実行承認待ち(draft)/ submit 待ち(open Change の水準条件充足)/ blocked(選択肢付き)/ 受入待ち(merged 後)/ 宙ぶらりんリンク(参照先消失)/ **成果なし succeeded**(run が succeeded だが worktree 変更ゼロかつセクション全欠落 — resume の導線付き。**終端(done/cancelled)の Request に紐づく run は除外**する — I-0028)/ **出力不正**(run が invalid_output — resume 導線付き・終端 Request 除外は同上)。**照合表の裏面**(自動で進められないもの=人間待ち)として同じ結合状態モデルから導出する
- `cst status [--project] [--json]` — Request × Change × Run の結合ビュー(Board・依頼詳細の元データ)
- `cst metrics [--json]` — git 履歴+run 記録の read-only 再走査。リードタイム(起票 → done)・ゲート待ち時間・水準別・project 別集計
- `cst explain <ref> [--json]` / `GET /api/explain?ref=` — 対象(Request / Change / run)の現在ステージ・成立/不成立条件(機械可読 code+根拠+解除条件)・verdict を返す。**照合表と同一の述語から生成**し説明専用ロジックを持たない(design-round-b2(ローカル設計記録))

## 書き

- `cst reconcile [--once] [--dry-run]` — 照合表の評価と実行。`--dry-run` は実行せず予定アクションを列挙する(自動運転のデバッグ手段)。ワンショット実行が基本形(常駐ループは serve の仕事)
- 承認系(human / operator のみ。権限表は architecture §3): `cst approve T-xxxx` / `cst submit <repo>:CH-x` / `cst accept T-xxxx` / `cst resolve <blocked-ref> --choice <n>` / `cst cancel <ref>` / `cst review <repo>:CH-x --verdict ...`(forge への 1:1 中継)
- 分流: `sections.json` の未分流項目 → `track issue new` / `track bug new`(`--backlog`・親依頼の project/level 複写・run への link 付き)。分流済みは `state/` の台帳に記録(冪等性の担保)。2026-07-27 改訂: 起票先を forge から tracker へ(design-workitem-unification(ローカル設計記録))

## 照合表(初期版。config のデータ。コードは解釈のみ)

| # | 条件 | アクション |
|---|---|---|
| 1 | ready・backlog でない・depends_on 全 done・WIP 余裕 | `forge lease` → 契約整形 → `run start`(--project・--knowledge を Request から複写)→ `track start`+link |
| 2 | run succeeded・workspace に未回収 commit | `forge collect` → `forge change new`(--task と level を複写)→ `track link` |
| 3 | change open・現 ps の verify 未実行 | `forge verify` |
| 4 | change open・repo の submit_rules(v3: require 全 kind pass ∧ verify)が human/operator の関与なしで充足し得る水準(既定: B=require[agent]+verify、C=require[]+verify)で条件充足 | `forge change submit`(自動)→ 事後 inbox 通知 |
| 5 | change merged・受入条件が機械的に全充足(定義: 水準 C、merged Change ≥1、open Change ゼロ、全 run succeeded、merged の verify green。S/A/B は常に inbox) | `track accept`(自動)。それ以外 → inbox(受入待ち) |
| 6 | run blocked / failed | inbox(選択肢付き。failed は「resume で再開」を合成) |
| 7 | sections.json に未分流の収穫 | 分流起票(track issue/bug new --backlog)+台帳記録 |
| 8 | merged / abandoned な Change のブランチ worktree が残存 | `forge return`(貸与の返却) |
| 9 | change open・レベルの submit_rules.require に agent を含む・現 ps に agent レビュー未実施・レビュー run 非実行中・ループ上限内 | レビュー worker 起動(read-only・自己レビュー遮断。[design-review-loop.md](../design-review-loop.md)・[design-submit-rules-v3.md](../design-submit-rules-v3.md)) |
| 10 | 現 ps の agent レビューが needs_fix・元実装 run に session あり・修正 run 非実行中 | `runner resume <元run>`(所見追送 — 元エージェントの続きとして修正) |
| 11 | agent レビュー回数がループ上限(既定 2)超過 | inbox「レビュー膠着」へエスカレーション |

- アクションはドメインのライブラリ関数(CLI と同一実装)または CLI で行い、**人間が同じコマンドを手で叩けば同じ結果になる**ことを保つ。dry-run は CLI 等価コマンド列を表示する(2026-07-26 改訂: exec 限定を廃止。runner のプロセス操作のみ exec)
- 各行は冪等に設計する(部分状態からの再実行で二重処理しない)。分散トランザクションは作らない

## serve(任意)

- HTTP API(CLI 動詞と 1:1)・ファイル監視 → フロントエンドへのライブ更新・reconcile ループ(on/off 可能)・通知(inbox の変化 → 設定されたコマンドへ委譲)
- serve 停止時もすべての操作が CLI で可能であること(ドメイン状態・ドメインルールを持たない。投影キャッシュのみ)

## フロントエンド

- **operator SKILL / MCP**: 対話エージェント(設計セッション・スマホの会話)から同一動詞を呼ぶ。起票〜設計〜承認の主要な入口。human セッション専用であり、worker には配線しない(runner プロファイルが保証)
- **WebUI**(C6・必要画面のみ): serve の API を描画するだけ。diff レビュー・Board など視覚優位の画面から

## e2e(完了条件)

- reconcile dry-run のゴールデンテスト(fixtures → 予定アクション列の一致)
- 実依頼 1 件の全自動一周(roadmap C5 の検証)
- serve 停止時の全操作・基底欠如時の劣化動作・worker から承認動詞が呼べないこと
