---
name: launchjob
description: Schedule commands or Claude Code prompts on this Mac, recurring or one-time, and check, stop or debug jobs that are already scheduled. Use for requests such as "every morning, do X", "every 30 minutes" or "once, tomorrow at 9", and for anything involving cron, launchd or launchctl.
---

# launchjob

Use `launchjob` instead of editing plists or calling `launchctl` or `crontab` directly. `launchjob help` lists every option. Add `--json` when you need to parse the output.

## Add a job

1. Run `launchjob list --json` to see whether a similar job exists. `add` replaces a job with the same name.
2. Add it with exactly one of `--cron`, `--every` and `--at`.

   ```sh
   launchjob add backup --cron "0 3 * * *" --cwd ~/src/app -- ./backup.sh
   launchjob add cleanup --at "+30m" -- /bin/zsh -c 'rm -rf ~/tmp/build && echo done'
   launchjob add morning-review --cron "0 9 * * 1-5" --cwd ~/src/app --claude "Review yesterday's commits and list problems, most important first"
   ```

3. Check it with `launchjob run <name>`. launchd's environment differs from a normal shell, so do this even if the command works by hand. It really runs the job, so ask the user first if the job does something irreversible, such as sending or deleting.
4. Tell the user the job's name, its next run and the result of the check.

`run` waits for the job to finish and returns its exit code. For a long job, start it with `--no-wait` and follow it with `status`. The job continues even if a waiting `run` is interrupted.

## Command or prompt

Use an ordinary command when the steps are the same every time. Use `--claude` only when the job needs judgment or a summary.

A `--claude` job runs unattended:

- Make the prompt self-contained. The job does not see this conversation and cannot ask questions. Write it in the language the user wants the answer in.
- It is read-only by default. If it needs to write or run commands, allow only what it needs, such as `--allow-tools "Read,Edit,Bash(npm test)"`, and tell the user what you allowed. The list replaces the default, so include `Read` and the like.
- Allow rules, hooks and MCP servers from the user's settings files are not used. Add `--unrestricted` to use them, but only if the user asks for it: the job may then do everything those rules allow, unattended. `--allow-tools` adds to them. Hooks and MCP servers from the project in `--cwd` also run without a trust dialog, so do not use it on a project the user does not trust.
- For heavy work, adjust `--timeout`, `--max-turns` and `--max-budget-usd`.

## Investigate a failure

1. Look at `status`, `error` and `exit_code` under `last_run` in `launchjob status <name> --json`. If `claude.denied_tools` is present, the job lacks permissions.
2. Read the output with `launchjob logs <name>`. Use `--run <ID>` for an earlier run.
3. Fix the job, `add` it again and check it with `run`. `--json` shows the values of `--env` variables as `***`; ask the user for them if you need to pass them again.

- `timed_out`: raise `--timeout` or make the job lighter. If there was no output, macOS may have been waiting for permission to access a folder such as Documents. Do not change any settings; ask the user to watch for a dialog while you `run` it again.
- `interrupted`: the job was stopped midway because it was changed, the user logged out or the Mac lost power.
- Command not found: jobs use the PATH from when they were added. Add the job again from a shell that can find the command.

## When a job did not run on time

`--cron` times that pass while the Mac is off or logged out are skipped. Times that pass during sleep run once on wake. `--every` starts counting again at every login, so use `--cron` for anything daily or less frequent. Mention this when adding a job whose timing matters.

## Stop or delete

Use `pause` and `resume` to stop and restart a job. `rm` also deletes the history, so use it only when the user asks to delete the job. `add`, `pause` and `rm` stop a run in progress.
