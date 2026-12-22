# launchjob

macOSのジョブ登録を、Claude Codeなどのエージェントが1行でできるようにするCLIです。`launchctl` とplistの代わりに使います。普通のコマンドも、`claude -p` のプロンプトも定期実行できます。

```sh
launchjob add backup --cron "0 3 * * *" -- ./backup.sh
launchjob add morning-review --cron "0 9 * * 1-5" --cwd ~/src/app --claude "昨日の変更をレビューして"
launchjob run morning-review      # launchdの環境で今すぐ実行し、出力と終了コードを返す
launchjob result morning-review   # エージェントの最終回答
```

## インストール

```sh
go install github.com/ken-tunc/launchjob@latest
```

`$(go env GOPATH)/bin` にPATHを通してください。plistはこのバイナリの場所を参照するので、移動したらジョブを `add` し直します。

エージェントに使い方を教えるSkillは、このリポジトリをcloneして登録します。

```sh
mkdir -p ~/.claude/skills
ln -s "$PWD/skills/launchjob" ~/.claude/skills/launchjob
```

## コマンド

| コマンド | 内容 |
| --- | --- |
| `add <名前> <予定> [オプション] -- <コマンド>` | 登録。同じ名前なら置き換え |
| `run <名前> [--no-wait]` | 今すぐ実行 |
| `list` / `status <名前>` | 次回予定、前回の結果、最近の履歴 |
| `logs <名前> [--run ID] [--lines N]` | 標準出力と標準エラー |
| `result <名前> [--run ID]` | `--claude` ジョブの最終回答 |
| `pause` / `resume` / `rm <名前>` | 停止、再開、削除(履歴も消える) |

すべて `--json` に対応しています。オプションの一覧は `launchjob help` で見られます。

予定は次のどれか1つを指定します。

- `--cron "0 9 * * 1-5"`: Macのローカル時刻
- `--every 30m`: 1分以上の間隔
- `--at "15:04"`: 1回だけ。`"+30m"` や `"2026-01-31 15:04"` も使えます。実行後は登録が外れ、履歴は `rm` するまで残ります

## 動作

- **環境:** 登録時の `PATH`、`LANG`、作業ディレクトリを保存し、コマンドは絶対パスに解決します。シェルの構文を使うときは `-- /bin/zsh -c '...'` とします。
- **タイムアウト:** 既定は1時間です。過ぎると子プロセスごと止めます。
- **通知:** 普通のジョブは失敗時だけ、`--claude` は毎回、macOSの通知を出します。`--notify` で変えられます。
- **スリープと電源オフ:** `--cron` は、スリープ中に過ぎた分を復帰後に1回だけ実行し、電源オフやログアウト中の分は実行しません。`--every` は、スリープ中の分を飛ばします。`--at` は、逃しても次の復帰時かログイン時に実行します。
- **実行中の変更:** 実行中のジョブに `add`、`pause`、`rm` を使うと、その実行は止まります。
- **保存先:** `~/.launchjob` に、ジョブごとに直近50回分を保存します。プロンプトと `--env` の値は平文ですが、読めるのは自分だけです。

## `--claude` ジョブ

- **権限:** 既定では、作業ディレクトリ内の読み取りと、`git log` などClaude Codeが読み取り専用と判定するコマンドだけを使えます。ほかのツールは `--allow-tools "Read,Edit,Bash(git commit *)"` のように指定します。許可していない操作は拒否され、`status --json` と `logs` に残ります。
- **設定ファイル:** `claude --restricted` で動かすため、`~/.claude/settings.json` などの許可ルール、フック、環境変数は使いません。必要な環境変数は `--env` で渡します。Claude Code 2.1.259以降が必要です。
- **上限:** 既定は50ターンです。`--max-turns` と `--max-budget-usd` で変えられます。金額はClaude Codeの推定値です。
- **続き:** セッションIDを保存しているので、`claude --resume <ID>` で会話を再開できます。
- **暴走防止:** 定期実行中のエージェントは、`launchjob` でジョブを登録、変更、実行できません。誤操作を防ぐためのもので、セキュリティ境界ではありません。

## うまく動かないとき

- **登録したら一度 `launchjob run` を実行してください。** 本番と同じlaunchdの環境で確認できます。
- **`Not logged in` と出る:** launchdから起動したClaude Codeがキーチェーンの認証情報を読めない場合があります。`claude setup-token` で作ったトークンを `--env CLAUDE_CODE_OAUTH_TOKEN=...` で渡す方法があります。
- **通知が出ない:** `osascript` から送るため、システム設定の「通知」で「スクリプトエディタ」を許可してください。
- **何も出力せずにタイムアウトする、または `Operation not permitted` と出る:** 書類、デスクトップ、ダウンロードの中のファイルは、macOSが許可するまでバックグラウンドのプロセスから読めません。`~/.claude` や `~/.config/git` が書類フォルダ内のdotfilesへのシンボリックリンクになっている場合も同じです。`launchjob run` の実行中に許可のダイアログが出たら許可してください。出ないときは、システム設定の「プライバシーとセキュリティ」の「フルディスクアクセス」に `launchjob` を追加する方法があります。ただし、範囲はMac全体に広がります。launchjobをビルドし直すと、もう一度許可が必要になる場合があります。

## 開発

```sh
go test ./...
LAUNCHJOB_E2E=1 go test ./...   # macOSのみ。実際のlaunchdに e2e-* を登録し、終了時に消す
```
