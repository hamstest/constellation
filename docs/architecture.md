# Constellation アーキテクチャ v2.0

要求は [requirements.md](requirements.md)。コンポーネント別の詳細契約は [contracts/](contracts/)。

## 1. コンポーネントと依存 DAG

```
フロントエンド(交換可能・ロジックゼロ)
  ターミナル CLI / operator SKILL・MCP / WebUI
        │ 同一の制御面(動詞)
constellation(conductor エンジン。ドメイン横断の読み書きが許される唯一の場所)
  ├ 読み: inbox / status / metrics
  ├ 書き: reconcile(照合表)/ 承認系動詞 / 収穫の分流
  └ serve(任意): HTTP API・ファイル監視・自動運転ループ・通知
        │ 一方向依存(CLI / ライブラリ呼び出し)
  ┌─────┴─┬──────────┬─────────────┐
tracker    forge      runner ──→ store
(基底 3 ツール: 互いを知らない・単体完結)
```

### 配置の 4 原則

1. 単一ドメインの読み書きは当該ドメインの CLI が持つ(`track list --json` 等)
2. 自分の出力の解釈は契約を定義した者が持つ(runner が出力契約セクションを抽出する)
3. ドメイン横断の読み書きは constellation のみ
4. 常駐(serve)が持つのは描画・監視・通知・ループのみ。ドメインルールを持たない

依存はソフトにする: runner は store 不在なら注入なしで劣化動作。constellation は存在する基底だけを集計する(tolerant)。下層のデータに上層への参照(trailer 等)が書かれてよいが、下層はそれを解釈しない文字列として保持するだけ。

## 2. 各コンポーネント

| コンポーネント | 責務(単体での価値) | 契約 |
|---|---|---|
| **tracker** | 依頼(Request)の台帳: 契約(目的/受入条件/検証方法)・状態・リンク・Backlog。単体で契約付き個人タスク管理 | [contracts/tracker.md](contracts/tracker.md) |
| **forge** | git リポジトリへの Change / レビュー / submit の拡張(in-repo ref、サーバレス)。worktree 貸与と回収。単体で人間のレビューフローにも使える(Issue/Bug は tracker に一元化) | [contracts/forge.md](contracts/forge.md) |
| **store** | 知識の保管(git リポジトリ)と決定的選択・lint・MCP シム。単体で任意のエージェント起動への知識注入に使える | [contracts/store.md](contracts/store.md) |
| **runner** | エージェント実行装置: 実行プロファイル・モデル CLI アダプタ・入力合成(知識注入)・プロセス管理・記録・抽出・resume・cancel。単体で実行ラッパーとして完結 | [contracts/runner.md](contracts/runner.md) |
| **constellation** | conductor エンジン: 判断キューの導出・照合ループによる自動運転・承認動詞・収穫分流・計測。serve でフロントエンドを載せる | [contracts/constellation.md](contracts/constellation.md) |

参照実装: forge は Gerrit(Change/patchset/submit 規則の ref 規約)と git-bug / git-appraise(in-repo 格納)。いずれも分散同期の設計は借りない(同一端末前提)。

## 3. 制御面と権限表

すべてのフロントエンドは constellation の同一動詞を使う。主体は 4 種: human(人間)、operator(人間の対話セッション内のエージェント。人間の明示指示を代行)、worker(runner が起動する作業エージェント)、conductor(自動運転)。

| 動詞 | human | operator | worker | conductor(自動) |
|---|---|---|---|---|
| 読み(inbox / status / metrics / show) | ○ | ○ | ○ | ○ |
| 起票(track new — kind 問わず) | ○ | ○ | ○ | ○(分流) |
| 実行承認(approve: draft→ready) | ○ | ○ | × | × |
| レビュー記録(review) | ○(kind=human) | ○(kind=operator) | × | ○(kind=agent のみ) |
| submit(マージ承認) | ○ | ○ | × | submit_rules が許す水準のみ自動(v3 既定: S=require[human,operator,agent] / A=require[operator,agent] / B=require[agent] / C=require[] — いずれも verify=true。design-submit-rules-v3(ローカル設計記録)) |
| 受入(accept: →done) | ○ | ○ | × | 受入条件が機械的に全充足の場合のみ |
| cancel / blocked 解消(resolve) | ○ | ○ | × | × |

worker への強制は runner の実行プロファイルで行う(operator ツールを配線しない)。この表は自己承認経路(作業者が自分の成果を承認する)の遮断が目的であり、以後のすべての設計変更でこの性質を保存する。

## 4. 相互運用規約

コンポーネント間の連携は文字列規約のみで行う。解釈するのは constellation だけで、各ドメインは不透明な文字列として保持する。

- **ID**: Request `T-000001` / Issue `I-000001` / Bug `B-000001`(いずれも tracker 採番・kind 別グローバル連番。2026-07-27 改訂: Issue/Bug は tracker へ一元化し repo プレフィックスを廃止)/ Change `<repo>:CH-000001`(forge 採番・リポジトリ内連番)/ run `run-<時刻順一意 id>`(runner 採番)。新規発行はゼロ埋め 6 桁・既存 4 桁 ID は有効(リーダーは桁幅許容)
- **git trailer**: Change メタデータの `task:` に `T-0001`。マージコミットに `Change: <repo>:CH-0001`
- **保護水準語彙**: `S / A / B / C`
- **契約セクション名**(tracker の本文): `## 目的` `## 受入条件` `## 検証方法`
- **収穫セクション名**(runner の出力契約): `## 発見した問題` `## 発見したバグ`(該当なしは「なし」)

## 5. データ配置

```
~/.constellation/               # 状態の親(場所は設定で変更可)
  tracker/                      # tracker home(git リポジトリ)
    requests/T-XXXXXX.md        # ほか issues/ bugs/(同一構造)
  store/                        # 知識リポジトリ(git)
    entries/<name>/entry.md
  runs/<run-id>/                # runner 記録(manifest / input / output / sections …)
  profiles/<name>.json          # runner 実行プロファイル
  config.json                   # constellation: 対象 repo 列挙・profiles 既定・WIP・通知コマンド・serve/terminal
  state/                        # constellation の分流台帳等(投影キャッシュは再生成可能)

対象リポジトリ(任意の場所):
  refs/constellation/*          # forge: Change / 設定(in-repo。issues/bugs は凍結レガシー)
  .constellation/worktrees/     # forge lease の worktree
```

## 6. 検証戦略

- **基底 3 ツール**: 他コンポーネントをインストールしない環境での単体 e2e を完了条件とする
- **runner**: store 無し / あり の 2 モード e2e。cancel でプロセス残留が無いこと(実測)
- **constellation**: reconcile dry-run のゴールデンテスト(fixtures → 予定アクション列)。serve 停止時に全操作が CLI で可能なこと。基底欠如時の劣化動作。worker から承認動詞が呼べないこと
- **移植コード**(worktree・merge 前提検査・回収・収穫パーサ): 特性テストを先に移してから移植する
