# 自動レビュー・修正ループ設計(2026-07-27 裁定)

実装後に agent レビューを起動し、修正が要れば**元の実装エージェントにセッション継続(resume)で追送**して直させる閉ループ。旧設計のレビュー往復の v2 版であり、runner の `resume`(session id 再開・手続き追送はラウンド非消費)を受け皿にする。

## 水準別 submit 規則の既定(2026-07-27 ユーザー裁定 — **本表は v2(2026-07-29)を経て v3(2026-07-29 裁定)により置換済みの歴史記録**。現行既定は [design-submit-rules-v3.md](design-submit-rules-v3.md) の 4×4 require 表)

| 水準 | submit の条件(いずれも verify green が前提) |
|---|---|
| S | **human 本人**の review pass(operator 代行不可) |
| A | human **または operator** の review pass |
| B | **agent レビュー pass で自動 submit** |
| C | verify green のみで自動 submit(agent レビューなし — 従来どおり) |

- reviews[] にレビュア種別 `kind: human | operator | agent` を記録し、submit 規則は kind を見る(`forge change review --kind`、既定 human。旧記録は human とみなす tolerant reader)
- agent レビューの起動対象は **S / A / B の open Change**(S/A では人間・operator の判断材料=前捌き、B ではゲート)。C は起動しない
- 自己承認遮断は不変(権限表 architecture §3): worker は review/submit 不可。operator の review 記録は kind=operator となり S では submit 条件を満たさない

## submit 規則 v2: 最終判断者+下位チェックの二層化(2026-07-29 ユーザー裁定 — **本節は v3(2026-07-29 裁定、[design-submit-rules-v3.md](design-submit-rules-v3.md) の 4×4 require 方式)により置換済みの歴史記録**。v2 キー(final/checks)は読み取りエラー+移行案内)

v1 の `review_kinds`(いずれかの kind の pass で可)は「最終判断者」しか表現できず、S/A で下位のチェックが不要に見える誤りがあった。実際の意図は**最終確認者以下の各層のチェックも実施する**こと。規則を二層に改める:

```json
"submit_rules": {
  "S": { "final": ["human"],            "checks": ["operator", "agent"], "verify": true },
  "A": { "final": ["human", "operator"], "checks": ["agent"],            "verify": true },
  "B": { "final": ["agent"],             "checks": [],                   "verify": true },
  "C": { "final": [],                    "checks": [],                   "verify": true }
}
```

- 判定: verify green ∧ **checks の各 kind に pass が存在** ∧ **final のいずれかの kind に pass が存在**(final 空= verify のみ)
- 旧形式 `review_kinds: [...]` の互換読みは 2026-07-29 R1 で終了(旧キーは null でもエラー+移行案内 — design-refactor-r1(ローカル設計記録))
- 運用への影響: A 級でも agent チェックが submit 前提になる。operator の手動フローでは Change 作成後に照合表行 9(レビュー起動)を経てから submit する(`cst reconcile --once` で起動可能)

## ループ(照合表への追加 3 行)

| # | 条件 | アクション |
|---|---|---|
| 9 | change open・レベルの require に agent を含む・現 ps に agent レビュー未実施・レビュー run 非実行中・ループ上限内 | レビュー worker 起動(下記入力合成)。task=`review:<repo>:CH-x` |
| 10 | 現 ps の agent レビューが needs_fix・元実装 run に session id あり・修正 run 非実行中 | `runner resume <元run> --input <所見追送md>`(新 run を立てず元エージェントの続き — 文脈保持) |
| 11 | agent レビュー回数がループ上限超過 | inbox「レビュー膠着」へエスカレーション(全所見+diff 導線付き) |

- 修正 commit は既存行 2 の回収で**新 patchset を固定**し、行 9 が新 ps を再レビューする。状態は forge メタ(reviews[]×ps)から全て導出 — 新しい台帳は作らない
- **ループ上限**: Change あたり agent レビュー既定 **2 周**(config `agent_review_max_rounds`)。旧実測「最悪 28 ラウンド浪費」への直接の対策
- resume 不能(session 消失・run 記録欠損)は inbox「レビュー修正不能」へ(手動 rerun の導線付き)

## レビュー worker

- **read-only**(codex: sandbox read-only / claude: 書込ツール非許可)。修正は必ず元エージェント側 — レビュアが直すと責任が混ざる
- **自己レビュー遮断**: レビュープロファイルが実装 run のプロファイルと同一なら起動拒否(conductor が検証)
- プロファイル解決: config `profiles.<project>.reviewer`(無ければ共有既定 `reviewer`)。実装が haiku・レビューが sol のような非対称を推奨
- 入力合成: 現 ps の diff+依頼の契約(目的・受入条件)+Change メタ(title/level)+レビュー観点知識(store — 検索エンジンへはレビュー文脈のクエリで問い合わせ、knowledge_base に pre-submission-check 等)
- 出力契約: **result.json を流用** — `verdict: pass | needs_fix` を summary と別フィールドで要求し、needs_fix 時は findings[](修正指示)を必須とする。conductor が pass → `forge change review --by <プロファイル名> --kind agent --verdict pass --notes <所見>`、needs_fix → findings を追送 md に整形して行 10 へ

## inbox / UI

- submit 待ち(require に human / operator を含む規則)には agent 所見を添付表示(人間・operator は「agent が通した上で」判断する)
- 新分類: 「レビュー膠着」(行 11)・「レビュー修正不能」(resume 不能)。いずれも次コマンド付き
- Change 詳細にレビュー往復の履歴(ps×review×verdict)を表示

## 移行

- 既存リポジトリ(constellation / stockresearch)の config ref の submit_rules を新既定へ更新
- 共有 `reviewer` プロファイルを新設(codex-sol/high・read-only・レビュー観点 knowledge_base)
- 権限表(architecture §3)の submit 行注記を水準別既定に合わせて更新。review 行は変更なし(conductor は kind=agent のみ記録可)
