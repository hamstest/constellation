# submit 規則 v3: 4×4 必須チェック方式(2026-07-29 ユーザー裁定)

[design-review-loop.md](design-review-loop.md) §submit 規則 v2(final + checks の二層)を**置き換える**。
ユーザー裁定: 「final と check で分ける必要はない。human / operator / agent / verify と S / A / B / C の 4×4 で、
チェックをつけた項目は確認必須。つけなかった部分は確認不要。下から順に確認して OK なら次が確認する」

## 1. データモデル

レベルごとに「必須チェックの集合」だけを持つ:

```json
"submit_rules": {
  "S": { "require": ["human", "operator", "agent"], "verify": true },
  "A": { "require": ["operator", "agent"], "verify": true },
  "B": { "require": ["agent"], "verify": true },
  "C": { "require": [], "verify": true }
}
```

- `require`: 当該レベルの change の submit に pass が必須な review kind の集合(部分集合 ⊆ {human, operator, agent})
- `verify`: verify green が必須か
- 上記が**既定値**(S=全員+verify / A=operator・agent+verify / B=agent+verify / C=verify のみ)。
  従来の「A はオーケストレーター承認で可・human 不要」を require に直接表現する

## 2. ゲート判定(forge submit)

- 条件: (`verify` 必須なら現行 ps の verify green)∧(`require` の**全 kind** に現行 ps の pass がある)
- v2 にあった「final はいずれか 1 つ」の OR 判定は**廃止**。集合の全充足のみ
- 判定は集合ベースで、pass の**記録順序は問わない**(順序の制御は cst 側の演出責務 — §3)

## 3. 確認の順序(cst / inbox / review loop)

- 順序は固定で **agent → operator → human**(下から上へ)。「下位が OK なら次が確認する」
- cst は下位の必須チェックが pass するまで、上位の確認待ちを**要対応(inbox)に出さない**:
  - agent が require に含まれ未 pass → 自動レビュー起動(review loop 現行 rows 9–11 のまま)。operator/human の行は出さない
  - agent pass 済(または不要)で operator が require に含まれ未 pass → operator の確認待ちを inbox に出す
  - operator まで揃って human が require に含まれ未 pass → human の確認待ちを inbox に出す
- review loop の起動条件は「レベルの require に `agent` が含まれ、現行 ps に agent pass が無い open change」に読み替える(現行の S/A/B 列挙を置換)

## 4. 旧形式の扱い(移行)

- v2 キー(`final` / `checks`)は R1 の方針どおり**読み取りエラー**(null でも検出)。エラーメッセージに移行コマンドを載せる
- 移行経路は既存の lenient 読みを踏襲: `forge config set submit_rules '<v3 JSON>'` は旧形式 config 上でも成功する
- マージ後、constellation / stockresearch の実 config を既定値へ移行する(オーケストレーター作業)

## 5. UI(repos.js 設定タブ)

- マトリクスを **4 列 × 4 行**に変更: 行 = S / A / B / C、列 = human / operator / agent / verify(チェックボックス)
- 見出し説明: 「チェックした項目が submit の必須条件。確認は agent → operator → human の順」
- final: / checks: のプレフィックス列は廃止

## 6. 変更範囲

- forge: `SubmitRule` 構造体(UnmarshalJSON の厳格検出は v2 と同じ方式で v3 スキーマに)、submit ゲート、config set の lenient 経路、既定値
- cst: `submitRuleFromForge` / inbox の確認待ち導出(§3 の順序ゲート)/ reconcile row 9 の起動条件 / explain の文言
- serve: `/api/repo-config` の入出力(v3 スキーマ)、repos.js のマトリクス
- docs: contracts/forge.md・contracts/constellation.md の該当節、design-review-loop.md に v3 への置換注記

## 受入条件

- 既定値が §1 のとおりに init される
- v2 形式 config は明示エラー + 移行コマンドで修復可能
- ゲート: require 全充足 + verify で submit が通り、欠けていれば拒否(kind ごとのテスト)
- inbox: 下位未 pass のとき上位の確認待ちが出ない(順序ゲートのテスト)
- UI: 4×4 マトリクスの保存往復で config が §1 スキーマになる
