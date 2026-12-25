---
name: launchjob
description: Schedule commands or Claude Code prompts on this Mac, recurring or one-time, and check, stop or debug jobs that are already scheduled. Use for requests such as "every morning, do X", "every 30 minutes" or "once, tomorrow at 9", and for anything involving cron, launchd or launchctl.
---

# launchjob

Use `launchjob` instead of editing plists or calling `launchctl` or `crontab` directly. `launchjob help` lists every option. Add `--json` when you need to parse the output.

## Add a job

1. Run `launchjob list --json` to see whether a similar job exists. `add` replaces a job with the same name; to change one, see below.
2. Add it with exactly one of `--cron`, `--every` and `--at`.

   ```sh
   launchjob add backup --cron "0 3 * * *" --cwd ~/src/app -- ./backup.sh
   launchjob add cleanup --at "+30m" -- /bin/zsh -c 'rm -rf ~/tmp/build && echo done'
   launchjob add morning-review --cron "0 9 * * 1-5" --cwd ~/src/app --claude "Review yesterday's commits and list problems, most important first"
   ```

3. Check it with `launchjob run <name>`. launchd's environment differs from a normal shell, so do this even if the command works by hand. It really runs the job, so ask the user first if the job does something irreversible, such as sending or deleting.
4. Tell the user the job's name, its next run and the result of the check.

`run` waits for the job to finish and returns its exit code. For a long job, start it with `--no-wait` and follow it with `status`. The job continues even if a waiting `run` is interrupted.

If a run stays silent for longer than expected, macOS may be waiting for an answer to a permission dialog. `run`, `status` and `logs` show a `hint` when that is possible. Do not answer the dialog or change any settings; ask the user to look at the screen.

## Change a job

`update` changes only what you give and keeps the rest, including hidden `--env` values, the history and whether the job is paused. Do not `add` the job again for this.

```sh
launchjob update backup --cron "30 6 * * 1-5"
launchjob update morning-review --allow-tools "Read,Edit" --timeout 2h
```

If you changed what the job does, and not only when, check it with `run` as above.

## Command or prompt

Use an ordinary command when the steps are the same every time. Use `--claude` only when the job needs judgment or a summary.

A `--claude` job runs unattended:

- Make the prompt self-contained. The job does not see this conversation and cannot ask questions. Write it in the language the user wants the answer in.
- It is read-only by default. If it needs to write or run commands, allow only what it needs, such as `--allow-tools "Read,Edit,Bash(npm test)"`, and tell the user what you allowed. The list replaces the default, so include `Read` and the like.
- If the agent must compose its own shell commands, such as pipelines or short scripts, you cannot list them in advance. Use `--allow-tools "Read,Bash" --permission-mode auto`: Claude Code's automated check then decides on each command. Prefer this over `Bash` without `auto`, which approves every command unchecked. If you can list the commands, do that and leave out `auto`, because with it a rule such as `Bash(npm test)` does not keep the agent from other commands. `auto` needs `--allow-tools` or `--unrestricted`. Tell the user that you used it.
- Allow rules, hooks and MCP servers from the user's settings files are not used. Add `--unrestricted` to use them, but only if the user asks for it: the job may then do everything those rules allow, unattended. `--allow-tools` adds to them. Hooks and MCP servers from the project in `--cwd` also run without a trust dialog, so do not use it on a project the user does not trust.
- With `--unrestricted`, take back what the job must not do unattended with `--deny-tools`, such as `--deny-tools "Bash(git commit *),Bash(git push *)"`. These rules win over every allow rule. They match the text of a command, so they prevent accidents but are not a sandbox: `git -C dir commit` gets past that example. `update` replaces the whole list, so repeat the rules to keep. Add `--no-mcp` if the job needs no MCP servers.
- For heavy work, adjust `--timeout`, `--max-turns` and `--max-budget-usd`.

## Investigate a failure

1. Look at `status`, `error` and `exit_code` under `last_run` in `launchjob status <name> --json`. If `claude.denied_tools` is present, the job lacks permissions or a `--deny-tools` rule stopped it, even if `status` is `succeeded`.
2. Read the output with `launchjob logs <name>`. Use `--run <ID>` for an earlier run.
3. Fix the job with `update` and check it with `run`. `--json` shows the values of `--env` variables as `***`. `update` keeps them, so you do not need to know them.

- `timed_out`: raise `--timeout` or make the job lighter. If there was no output, macOS may have been waiting for permission to access a folder such as Documents. Ask the user to watch for a dialog while you `run` it again.
- `interrupted`: the job was stopped midway because it was changed, the user logged out or the Mac lost power.
- Command not found: jobs use the PATH from when they were added. Pass a PATH that has the command with `launchjob update <name> --env PATH=...`. If the job's own program has moved, give its command (`-- <command>`) or prompt (`--claude "<prompt>"`) to `update` again, which looks the program up again.

## When a job did not run on time

`--cron` times that pass while the Mac is off or logged out are skipped. Times that pass during sleep run once on wake. `--every` starts counting again at every login, so use `--cron` for anything daily or less frequent. Mention this when adding a job whose timing matters.

## Stop or delete

Use `pause` and `resume` to stop and restart a job. `rm` also deletes the history, so use it only when the user asks to delete the job. `add`, `update`, `pause` and `rm` stop a run in progress.

To stop a job until a date, pause it now and add a one-time job that resumes it before the first run that should happen again. Leave some time in between, because the Mac may be asleep or off. `add` saves the full path of `launchjob`, so the plain name is enough. `--cwd ~` matters: in a project under Documents, the job could wait for a permission dialog that nobody answers.

```sh
launchjob pause morning-review
launchjob add morning-review-resume --at "2027-01-03 12:00" --cwd ~ -- launchjob resume morning-review
```
