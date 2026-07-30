# ロードマップ v2.1

## 進捗(2026-07-30 現在)

- **C1〜C6: 完了・実運用中**(C1=2026-07-25、C5 完了=2026-07-26 で旧版・akasha 退役、C6 の UI は v3.1 まで反復 — 現行規約は [design-ui.md](design-ui.md))
- C6 以降の主な拡張: TS→Go 全面移行・work item 一元化(6 桁採番)・知識供給 v2・自動レビューループ+submit 規則 v3・Web ターミナル(Tailscale 遠隔)・ロード最適化 L1(/api/request 5s→145ms)
- **C7: 残**(実 run データ蓄積待ち): I-0026 知識帰属集計 → I-0036 採用実測ランキング → I-0034 curator v2 → I-0037 リンクグラフ

改版履歴:

- v2.1(2026-07-25): 構築順を全体設計から再導出。v2.0 の順序(tracker 先行)は旧設計の「管理系 → 実行系 → UI」の名残であり、並行運用中は旧版が管理系の価値をカバーしているため前倒しの利益が薄かった
- v2.0(2026-07-25): C1〜C5(git 履歴参照)

順序の原則(全体設計からの導出):

1. **最も新規性の高い設計を最初に実証する** — forge の in-repo ref モデル(統一 Change 受け入れ)は全設計の要石であり、問題があるなら最初に知る
2. **順序は依存でなくリスクと価値で決める** — ソフト依存設計(劣化動作が仕様)により、どのコンポーネントも単体で即実用になる。依存順に積む必要がない
3. **各フェーズの完了条件は e2e+実運用投入** — 人工検証でなく、その日から実作業に使うことをもって完了とする
4. **切替時点で旧版比の機能後退を作らない** — 知識注入(store)は切替(C5)より前に置く

各フェーズは着手時に部分設計(design-cN.md)を書く。旧版(v1・非公開)と akasha-system は C5 完了まで並行運用する。

## C1 — forge(Change の一周。要石の実証)

- in-repo ref(Change / Issue / Bug / config)・patchset ref・レビュー記録・submit 規則・lease / return・collect・merge 前提検査(旧版から特性テストごと移植)
- 検証: 単体 e2e(contracts/forge.md)。**実運用投入 — 現在手動で行っているエージェント作業(対話セッションでの開発)の成果を、その日から Change として受け入れる**。本リポジトリ自身を forge 管理下に置く(セルフホスト: C2 以降の開発は自分の forge で受け入れる)

## C2 — runner(委任の実行。信頼機構の稼働)

- 実行プロファイル・アダプタ(claude / codex)・書込禁止パス(テスト所有権)・env allowlist・detach / cancel・記録・セクション抽出・resume。store 無しモード(知識注入なし)で開始し、必要な知識は当面契約文に手で含める
- 検証: store 無しモード e2e。cancel でプロセス残留なし(実測)。**実運用投入 — 契約ファイル+`run start` で委任し、C1 の forge で受け入れる半自動ループに日常の委任作業を移す**(tracker・conductor 不要で回ることが設計の主張どおりであることの実証)

## C3 — store(知識。注入の同等性回復)

- 知識リポジトリ形式・`know select`(決定的)・search / get・lint・MCP シム(2 ツール)・runner との接続(マニフェスト記録)・akasha-store 資産の内容変換
- 検証: 決定性 e2e(同一コミット+同一クエリ → 同一マニフェスト)。MCP と CLI の出力一致。**実 run が知識注入付きで走り、manifest から再現情報が読めること**(旧 akasha 併用時と遜色ない注入品質)

## C4 — tracker+inbox(台帳と判断キュー)

- tracker CLI(起票・契約・状態・リンク・backlog)・constellation 読み側(`cst inbox` / `cst status`。存在する基底だけ集計する tolerant 実装)
- 検証: 単体 e2e。**実運用投入 — 新規依頼を tracker 起票で開始し、承認待ち / submit 待ち / blocked が inbox に導出される**(判断の見落としがゼロになる)

## C5 — conductor 自動運転+operator(切替)

- reconcile(照合表・dry-run)・承認動詞・収穫分流・WIP 制御・operator SKILL / MCP(対話エージェントからの操作・承認)
- 検証: dry-run ゴールデンテスト。**実依頼 1 件が「起票 → 承認 → 自動一周(lease → run → change → verify)→ 会話または CLI での submit 承認 → merged → done」**。worker から承認動詞が呼べないこと
- **完了で旧版と akasha-system の並行運用を終了**(全機能が新系統でカバーされる)

## C6 — serve+WebUI(必要な画面のみ)

- serve: HTTP API(動詞と 1:1)・ファイル監視 → ライブ更新・自動運転ループ・通知(設定コマンドへ委譲)
- WebUI: diff レビュー・Board など視覚優位が実証された画面から。Inbox・Metrics はターミナル / 会話で足りる間は作らない
- 検証: serve 停止時も全操作が CLI で可能。スマホ(会話フロントエンドまたは WebUI)から承認一周

## C7 — 較正と計測(運用しながら)

- C 級 auto-submit の opt-in 展開・検証資産ループ(欠陥 → チェック変換)の運用定着・metrics 拡充
- 検証: 実運用数依頼で、判断回数・リードタイム・ゲート待ち時間が旧版実測より改善していること
