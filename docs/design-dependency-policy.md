# 依存方針の明確化(2026-07-27 ユーザー裁定)

「依存最小」は**コンポーネント(tracker / forge / store / runner)間の結合**の話であり、外部ライブラリを一切使わず自作するという意味ではない。必要なライブラリは追加してよい。特にフロントエンドはライブラリを使った方が良い場面が多い。

## 採用(2026-07-27)

- **gopkg.in/yaml.v3**: tracker / store の frontmatter 解析を手書きパーサから置換(二重実装と YAML 端ケース非対応の解消)。**出力(シリアライズ)形式は現行と同一に固定**し、既存ファイルに差分を出さない
- **github.com/stretchr/testify**: テスト assertion の定型削減。新規・改修テストから使用し、既存は触った時に移行(漸進)
- (既採用)github.com/chromedp/chromedp: ブラウザ回帰(-tags browser・verify 非包含)
- Web ターミナル関連([design-terminal.md](design-terminal.md)・スパイク実測済み): **xterm.js 5.5.0+fit addon**(webui/vendor/ にコミット)・**github.com/coder/websocket**・**github.com/UserExistsError/conpty v0.1.4**

## WebUI 技術スタック選定(2026-07-27)

**ノービルド・ベンダリング構成を採用**:

- **Preact + htm**(htm/preact standalone ESM 1 ファイル ~13KB を webui/vendor/ にコミット)を UI コンポーネント基盤とする。新規画面(ターミナル領域から)は Preact で書き、既存 vanilla ビューは触った時に段階移行。core.js の共通ヘルパー(API 呼び出し・語彙適用等)は継続利用
- 選定理由: ビルドパイプライン不要(go:embed・CSP 'self'・verify 無変更)/ **codex 委任のオフライン制約と両立**(npm install 不要)/ 4,000 行超に育った手書き DOM の宣言化
- Vite+TypeScript の本格ビルドは**保留**。再検討トリガー: ベンダリング依存が増殖する・UI が 1 万行規模になる・型起因の不具合が繰り返される、のいずれか。Preact コードはそのまま移植可能なので連続的に移行できる

## 見送り

- CLI フレームワーク(cobra 等): 自作 argparse(86 行)で足りている
- JSON schema ライブラリ: result.json 検証は小さく安定
- Vite+TS ビルドパイプライン: 上記トリガーまで保留

## 原則(変わらないもの)

- コンポーネント間の依存 DAG(一方向・基底 3 者は互いを知らない)は不変
- codex 委任(ネットワーク不可)の前提: 新規ライブラリの `go get` / ベンダリングは呼び出し側が worktree に用意してから委任する
