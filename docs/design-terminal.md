# Web ターミナル設計(2026-07-27)

WebUI に xterm.js のターミナルを載せ、**オーケストレーター(operator セッション)の入口**にする。Tailscale 越しにスマホから全操作(依頼の起案 → 対話 → 承認)が完結する。ターミナル内で `claude` 等の対話 CLI を動かすのが主用途で、権限表上は human/operator の入口であり worker 権限系に影響しない。

## 構成

```
ブラウザ(xterm.js + fit addon — ベンダリング・CSP 'self')
   │ WebSocket(同一オリジン /api/terminal/ws)
serve(cst) — セッション管理・リングバッファ・認可
   │ ConPTY(Windows 擬似コンソール)
シェルプロセス(claude / PowerShell — 設定で定義)
```

- Go 依存: `github.com/coder/websocket`(WS)+ `github.com/UserExistsError/conpty` v0.1.4(ConPTY)。Unix は当面対象外(本機は Windows。抽象だけ切っておく)
- xterm.js は `webui/vendor/` にコミット(自己完結・CSP 変更は connect-src の ws 明示のみ)

## 実現性確認(2026-07-27 スパイク実測)

- **ConPTY**(UserExistsError/conpty v0.1.4): PowerShell を擬似コンソール下で起動 → Resize(120x30)→ VT 出力の捕捉 → 正常終了(exit=0)まで本機(Windows 11)で確認。注意: プロセス終了後は `Close()` を呼ばないと Read が解除されない(実装で必須)
- **xterm.js 5.5.0 + fit addon**(ベンダリング・CDN 参照なし): ヘッドレス Chrome で描画し、CJK 混じりの書き込みがバッファに正しく載ることを確認(`hello-xterm-テストok`)
- xterm.js↔WS↔ConPTY は VS Code 統合ターミナルと同一の実証済み構成。代替検討: hterm(保守の勢い・単体配布性で劣後)/ jQuery Terminal(VT エミュレータではなく REPL 風 — TUI 不可)/ ttyd・gotty(独立サーバ型 — serve 内蔵の本要件に不適合だが、アーキテクチャの先行実証として参考)→ **xterm.js 一択で妥当**

## セッションモデル

- `POST /api/terminal/sessions {shell}`(旧 {profile} 入力は R1 で廃止) → セッション生成(ConPTY 起動)。`GET /api/terminal/sessions` 一覧 / `DELETE .../<id>` 強制終了
- `GET /api/terminal/ws?session=<id>` — WS 接続。入出力の中継+resize メッセージ
- **切断してもセッションは生存**(スマホ回線の切断耐性)。サーバ側リングバッファ(既定 10,000 行相当)を保持し、再接続時に再生する。serve 終了時は全セッションを子プロセスごと確実に停止(runner の Job Object と同じ規律)
- シェル定義は config `terminal.shells`: `{"operator": {"command": ["claude"], "cwd": "..."}, "shell": {"command": ["powershell.exe", "-NoLogo"]}}`

## セキュリティ(シェル公開は API より一段危険 — 明示的な多重ガード)

1. **既定無効**: config `terminal.enabled: false`。有効化は明示操作
2. **トークン必須**: `terminal.token`(有効化時に必須・空なら起動拒否)。WS ハンドシェイクと sessions API で定数時間比較。UI は初回にトークン入力(ブラウザ保存可)
3. 既存の防御をそのまま適用: serve は 127.0.0.1 バインドのまま(遠隔は Tailscale serve のプロキシ — 転送とアクセス制御は Tailscale 側の責務)・Origin/Host loopback 検証(WS ハンドシェイクにも適用)・セキュリティヘッダー
4. **信頼ホストの追加(2026-07-27 追補)**: Tailscale Serve 経由では Host/Origin が `<マシン>.ts.net` になり loopback 検証に落ちるため、config `serve.trusted_hosts: [<hostname>...]` を新設する。検証は「loopback **または** trusted_hosts に一致(ホスト名完全一致・ポート不問・スキームは https/http 許容)」。既定は空(= loopback のみ、従来どおり)。バインドは変更しない — 信頼するのは転送経路の Host 表記だけで、露出面は増えない
4. ターミナルは human/operator の入口。worker(runner 起動のエージェント)には一切配線されない

## UI(新ナビ領域「ターミナル」)

- セッション一覧(shell・起動時刻・状態)+新規作成+アタッチ。xterm.js 全画面表示+fit addon でリサイズ追従
- **モバイル補助キーバー**: Esc / Tab / Ctrl / ↑↓←→ / Enter のタップバー(参考記事の主要な痛点である IME・ソフトキーボード対応。IME 確定文字列は input イベント経由で送出)
- 領域ナビ・1 画面完結・要求時ロードの既存 UI 規約に従う

## 実装範囲

serve(sessions API・WS 中継・ConPTY・リングバッファ・トークン認可・終了時清掃)/ WebUI(ターミナル領域+xterm.js 配線+補助キーバー)/ config(terminal 節+validate 連動)/ テスト(セッション生死・再接続再生・認可拒否・Origin 拒否。ConPTY 実起動は Windows 実環境テスト、-short では skip)
