# 初期セットアップ手順書(git clone → 開発開始)

clone 直後の環境で初期セットアップを完遂するための実行手順書。読者=セットアップを実行するエージェント。各手順は確認コマンド付きで、上から順に実行すれば [orchestrator.md](orchestrator.md) の運用にそのまま入れる状態になる。

以下、`<home>` はユーザーのホームディレクトリ(例: `C:/Users/<user>`)、`<repo-root>` はこのリポジトリの絶対パス(例: `C:/constellation`)。パスは config・プロファイル内ではスラッシュ区切りの絶対パスで書く。

## 0. ユーザーに確認すること(最初にまとめて聞く)

以下は環境・好みで変わる設定。決め打ちせず、必ず本人に確認してから進める。

1. 管理対象に登録するリポジトリ(ラベルと絶対パス)。このリポジトリ自身も登録するのが通例
2. 利用可能なエージェント CLI(claude / codex のどちらが入っているか)と、実装用・レビュー用それぞれに使うモデル名
3. 既存の知識 store(`~/.constellation/store`)を持ち込むか、新規作成か
4. 同時実行の上限(WIP)。既定案: global 2 / per_project 1
5. セットアップ完了後に WebUI(`cst serve`)を起動するか、以後の起動・停止を誰が行うか。Web ターミナル・スマホ(Tailscale)利用の要否
6. レベル別 submit 規則(S/A/B/C ごとの必須確認)を既定のままとするか(§5 参照)

## 1. ビルド

```powershell
cd <repo-root>
go build -o .constellation/bin/ ./cmd/...
```

確認: `.constellation/bin/` に `cst / track / forge / know / runner` の 5 バイナリができていること(Go 1.26)。

## 2. home ディレクトリと config.json

`<home>/.constellation/` 配下に `tracker/`・`profiles/` を作成し、`<home>/.constellation/config.json` を作る:

```json
{
  "tracker_home": "<home>/.constellation/tracker",
  "runner_home": "<home>/.constellation",
  "repos": {
    "constellation": "<repo-root>"
  },
  "profiles": {
    "constellation": { "default": "dev" }
  },
  "wip": { "global": 2, "per_project": 1 },
  "bins": {
    "forge": "<repo-root>/.constellation/bin/forge.exe",
    "track": "<repo-root>/.constellation/bin/track.exe",
    "know": "<repo-root>/.constellation/bin/know.exe",
    "runner": "<repo-root>/.constellation/bin/runner.exe"
  },
  "agent_review_max_rounds": 3
}
```

- `repos` には §0-1 で確認したリポジトリをすべて登録し、`profiles` にも同じラベルで既定プロファイルを指定する
- `wip` は §0-4 の回答に合わせる

## 3. runner プロファイル(実装用 dev + レビュー用 reviewer)

`<home>/.constellation/profiles/` に最低 2 つ置く。`{run_dir}` `{skills_dir}` `{project}` は runner が展開するプレースホルダなのでそのまま書く。以下の雛形の `adapter` / `model` / `effort` は一例 — §0-2 の回答で置き換える。`knowledge_base` は store に実在するエントリ名のみ列挙する(該当がなければ空配列でよい。`know list` 相当は `know lint` 後に store の `entries/` を見る)。

`dev.json`(実装用・書込可):

```json
{
  "adapter": "claude",
  "model": "haiku",
  "effort": "low",
  "write_deny": ["**/*_test.go"],
  "env_allowlist": [],
  "mcp_servers": {
    "know": {
      "command": "<repo-root>/.constellation/bin/know.exe",
      "args": ["mcp", "--store", "<home>/.constellation/store",
               "--log", "{run_dir}/mcp.jsonl",
               "--skills-dir", "{skills_dir}", "--project", "{project}"]
    }
  },
  "knowledge": ["--store", "<home>/.constellation/store"],
  "extra_args": ["--permission-mode", "acceptEdits", "--allowedTools", "Bash"],
  "knowledge_base": ["focused-implementation", "pre-submission-check"]
}
```

`reviewer.json`(自動レビュー用・read-only 必須):

```json
{
  "adapter": "codex",
  "model": "gpt-5.6-sol",
  "effort": "high",
  "sandbox": "read-only",
  "write_deny": ["**"],
  "env_allowlist": [],
  "mcp_servers": {
    "know": {
      "command": "<repo-root>/.constellation/bin/know.exe",
      "args": ["mcp", "--store", "<home>/.constellation/store",
               "--log", "{run_dir}/mcp.jsonl",
               "--skills-dir", "{skills_dir}", "--project", "{project}"]
    }
  },
  "knowledge": ["--store", "<home>/.constellation/store"],
  "extra_args": [],
  "knowledge_base": ["pre-submission-check", "design-judgment"]
}
```

- adapter が 1 種しか使えない環境では reviewer も同じ adapter にする(sandbox read-only は維持)
- codex 実装用など追加プロファイルは dev.json を雛形に `sandbox: "workspace-write"` で作る

## 4. 知識 store

- 新規: `know init` で `<home>/.constellation/store` を作成
- 既存を持ち込む場合: store ディレクトリごと配置
- いずれも `know lint` が通ることを確認

## 5. 対象リポジトリの forge 初期化

config の `repos` に登録した各リポジトリで:

```powershell
cd <各リポジトリ>
forge init
```

submit 規則はレベル別の既定(S=human+operator+agent / A=operator+agent / B=agent / C=なし、全レベル verify 必須)が入る。**誰の確認を必須にするかはこの設定がすべて**(require に human を含まないレベルはエージェント判断で submit される)。§0-6 の回答に従い、変更する場合は `forge config set submit_rules '<JSON>'` か WebUI のリポジトリ管理 → 設定タブで調整する。

## 6. 検証

```powershell
cst config validate   # 設定の静的検査
cst doctor            # config・各ドメイン・バイナリの read-only 診断
```

`cst doctor` が全行 healthy になるまで先へ進まない(エラーは該当手順に戻って修正)。

## 7. 任意設定(§0-5 で要望があった場合のみ)

- **WebUI**: `cst serve`(既定 127.0.0.1:9700)。起動するか確認し、希望があれば起動する(以後の起動・停止を誰が行うかは §0-6 の方針に従う)
- **Web ターミナル**: config に `terminal.enabled: true`・`terminal.token`(ランダム hex)・`terminal.shells` を設定
- **スマホ利用**: `tailscale serve --bg 9700` でプロキシし、config の `serve.trusted_hosts` に ts.net ホスト名を追加

## 8. 動作確認(一周)と開発開始

C 級(verify のみで submit 可)の小さな依頼を一周させて動作確認する:

```powershell
track new --kind request --title "セットアップ動作確認" --project <repo> --level C
# 契約(目的・受入条件・検証方法)を track edit T-xxxxxx --body - で記入
cst approve T-xxxxxx
cst reconcile --once     # 以後も進行はこれを回す
cst status               # run の進行を確認
cst submit <repo>:CH-xxxxxx   # verify green 後
cst accept T-xxxxxx
```

一周通れば完了。以後の運用は [orchestrator.md](orchestrator.md) に従う。
