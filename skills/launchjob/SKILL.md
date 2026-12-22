---
name: launchjob
description: macOSでコマンドやClaude Codeのプロンプトを定期実行・予約実行する。「毎朝〜して」「30分ごとに」「明日9時に一度だけ」などの依頼や、登録済みジョブの確認、停止、失敗調査に使う。Schedule recurring or one-time jobs on this Mac (cron, launchd, launchctl).
---

# launchjob

plistや `launchctl`、`crontab` を直接触らず、`launchjob` を使う。全オプションは `launchjob help` で見られる。結果を読み取るときは `--json` を付ける。

## 登録する

1. `launchjob list --json` で、似たジョブがないか確かめる。`add` は同じ名前のジョブを置き換える。
2. 登録する。予定は `--cron`、`--every`、`--at` のどれか1つ。

   ```sh
   launchjob add backup --cron "0 3 * * *" --cwd ~/src/app -- ./backup.sh
   launchjob add cleanup --at "+30m" -- /bin/zsh -c 'rm -rf ~/tmp/build && echo done'
   launchjob add morning-review --cron "0 9 * * 1-5" --cwd ~/src/app --claude "昨日のコミットをレビューし、問題を重要な順に挙げて"
   ```

3. `launchjob run <名前>` で動作を確かめる。launchdの環境は普段のシェルと違うので、手元で動いたコマンドでも省略しない。ただし本当に実行されるので、送信や削除など取り消せない処理を含むなら、先にユーザーに確認する。
4. ユーザーに、名前、次回の予定、確認の結果を伝える。

`run` は終了まで待ち、ジョブの終了コードを返す。長くかかるなら `--no-wait` で始めて `status` で見る。待っている `run` を中断しても、ジョブは続く。

## コマンドかプロンプトか

毎回同じ手順で済むなら普通のコマンドにする。判断や要約が必要なときだけ `--claude` を使う。

`--claude` のジョブは無人で動く。

- プロンプトだけで完結させる。この会話の内容は引き継がれず、質問もできない。
- 既定は読み取り専用。書き込みやコマンドが要るなら `--allow-tools "Read,Edit,Bash(npm test)"` のように必要な分だけ許可し、何を許可したかユーザーに伝える。指定すると既定の一覧は置き換わるので、`Read` なども含める。
- ユーザーの設定ファイルの許可ルールとフックは使われない。
- 重い作業なら `--timeout`、`--max-turns`、`--max-budget-usd` を調整する。

## 失敗を調べる

1. `launchjob status <名前> --json` の `last_run` で、`status`、`error`、`exit_code` を見る。`claude.denied_tools` があれば、許可が足りない。
2. `launchjob logs <名前>` で出力を見る。過去の回は `--run <ID>` で指定する。
3. 直したら `add` で登録し直し、`run` で確かめる。

- `timed_out`: `--timeout` を延ばすか、処理を軽くする。出力が空なら、macOSが書類フォルダなどへのアクセス許可を待っていた可能性がある。設定は変えず、`run` をやり直す間にダイアログが出ないか、ユーザーに見てもらう。
- `interrupted`: ジョブの変更、ログアウト、電源断などで途中で止まった。
- コマンドが見つからない: 登録時に見えていたPATHで動く。PATHの通ったシェルから `add` し直す。

## 予定どおりに動かなかったとき

電源オフやログアウト中に過ぎた `--cron` は実行されない。スリープ中の分は、復帰後に1回だけ実行される。この制約は、時刻が大事なジョブの登録時にも伝える。

## 停止と削除

`pause` と `resume` で止めたり再開したりできる。`rm` は履歴も消すので、ユーザーが削除を求めたときだけ使う。`add`、`pause`、`rm` は、実行中のジョブを止める。
