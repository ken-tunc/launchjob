# launchjob

A CLI that lets agents such as Claude Code schedule jobs on macOS in one line, without touching `launchctl` or plists. It runs ordinary commands as well as `claude -p` prompts.

```sh
launchjob add backup --cron "0 3 * * *" -- ./backup.sh
launchjob add morning-review --cron "0 9 * * 1-5" --cwd ~/src/app --claude "Review yesterday's changes"
launchjob run morning-review      # run now under launchd; returns the output and exit code
launchjob result morning-review   # the agent's final answer
```

## Install

```sh
brew install ken-tunc/tap/launchjob
```

`brew upgrade launchjob` updates it, and the jobs you have added keep working.

You can also use `go install github.com/ken-tunc/launchjob@latest`. Make sure `$(go env GOPATH)/bin` is on your PATH.

The plists point at the binary that added the job. After switching from one way of installing to the other, `pause` and `resume` each active job with the new binary before you delete the old one. This stops a run in progress. If a job's own command is `launchjob`, such as one that resumes another job, it has saved the full path of the old binary too: change it with `launchjob update <name> -- /path/to/new/launchjob resume <other>`.

`launchjob skill` prints a guide for agents that matches the installed version. To make it a Claude Code Skill, save it, and save it again after each update:

```sh
mkdir -p ~/.claude/skills/launchjob
launchjob skill > ~/.claude/skills/launchjob/SKILL.md
```

## Commands

| Command | What it does |
| --- | --- |
| `add <name> <schedule> [options] -- <command>` | Register a job, replacing any job with the same name |
| `update <name> [schedule] [options] [-- <command>]` | Change only what is given and keep the rest |
| `run <name> [--no-wait]` | Run it now |
| `list` / `status <name>` | Next run, last result and recent history |
| `logs <name> [--run ID] [--lines N]` | Standard output and standard error |
| `result <name> [--run ID]` | Final answer of a `--claude` job |
| `pause` / `resume` / `rm <name>` | Stop, restart or delete (`rm` also deletes the history) |
| `skill` | Print the guide for agents |

Every command accepts `--json`. `launchjob help` lists all options.

Give exactly one schedule (`update` also works without one):

- `--cron "0 9 * * 1-5"`: in the Mac's local time
  - If both day fields are given, the job runs when either matches, as in other crons. A full range such as `1-31` counts as given, so `0 0 1-31 * 1` runs every day; only a field starting with `*` leaves the choice to the other one
  - Day-of-week steps need `*` or a range: write `5-7/2` (Friday and Sunday), because crons disagree on whether `5/2` includes Sunday
- `--every 30m`: a fixed interval of at least one minute
- `--at "15:04"`: once. `"+30m"` and `"2026-01-31 15:04"` also work. It means that wall clock time wherever the Mac is, like `--cron`. The job is unloaded after it runs, and its history stays until you `rm` it

## Behavior

- **Environment:** `add` saves the current `PATH`, locale and working directory, and resolves the command to an absolute path. For shell syntax, use `-- /bin/zsh -c '...'`.
- **Timeout:** one hour by default. The job is stopped along with its child processes.
- **Notifications:** ordinary jobs send a macOS notification when they fail, and `--claude` jobs send one every time. Change this with `--notify`.
- **Sleep and power-off:** `--cron` times missed during sleep run once on wake, and times missed while powered off or logged out are skipped. `--every` skips intervals that pass during sleep and starts counting again at every login, so use `--cron` for intervals of a day or more. A missed `--at` runs at the next wake or login.
- **Updating a job:** `update` keeps everything you do not name, including the `PATH` from `add`, `--env` values and the history. A paused job stays paused. A one-shot job that has run needs a new `--at`.
- **Changing a running job:** `add`, `update`, `pause` and `rm` stop the current run. A job cannot use them on itself.
- **Changing a job from two places at once:** `add`, `update`, `run`, `pause`, `resume` and `rm` take turns when they are about the same job, so the result is as if they had come one after the other. A command that has waited for a minute gives up without changing anything.
- **Storage:** the last 50 runs of each job are kept in `~/.launchjob`. Prompts and `--env` values are stored in plain text, readable only by you. `--json` output shows `--env` values as `***`.

## `--claude` jobs

- **Permissions:** by default the agent can only read files in the working directory and use commands that Claude Code classes as read-only, such as `git log`. Allow more with, for example, `--allow-tools "Read,Edit,Bash(git commit *)"`. Anything else is denied and shown in `status --json` and `logs`.
- **Commands you cannot list in advance:** with `--permission-mode auto`, Claude Code's [automated check](https://code.claude.com/docs/en/permission-modes) decides on actions that no rule allows, instead of denying them all. This suits agents that write their own pipelines and short scripts: `--allow-tools "Read,Bash" --permission-mode auto` has each command checked, while the same tools without `auto` approve every command unchecked.
  - It needs `--allow-tools` or `--unrestricted`, because it can approve more than reading.
  - Without `--unrestricted`, `--allow-tools` still decides which built-in tools the agent has. But a rule such as `Bash(git log *)` no longer limits it to those commands: they run without the check, and all others go through it. In the same way, one `mcp__` tool makes the others of your MCP servers available for checking.
  - File edits in the working directory are approved without the check if the agent has a tool for them.
  - The check can make mistakes, and it is not a sandbox. What it blocks is denied and shown like any other denial.
  - Where auto mode is not available, for example with an old model, launchjob does not let a plain `Bash` approve everything: such commands are denied. With `--unrestricted`, allow rules in your settings files still count.
- **Settings files:** jobs run with `claude --restricted`, so allow rules, hooks and environment variables from files such as `~/.claude/settings.json` are not used. Pass the environment variables you need with `--env`. This requires Claude Code 2.1.259 or later.
- **Using your own settings:** `--unrestricted` leaves out `--restricted`, so the job uses your allow rules, hooks, environment variables and MCP servers as an interactive session does.
  - It may do whatever your allow rules permit, including writing, without `--allow-tools`. If you give `--allow-tools`, it adds to those rules instead of replacing the default, and file tools are no longer confined to the working directory: `Read` alone allows reading any file.
  - Unless you use `--permission-mode auto`, whatever would ask for permission is still denied, because nobody is there to answer. A `defaultMode` in your settings, such as `auto`, is not used; give `--permission-mode auto` instead.
  - Use it only with a working directory you trust. Claude Code shows no trust dialog in unattended runs, so hooks, environment variables and MCP servers from the project's own `.claude/settings.json` and `.mcp.json` can run even if you never trusted that folder. The project's allow rules, by contrast, only count once you have trusted the folder.
  - Environment variables in the settings files win over `--env` when both set the same name.
  - If `CLAUDE_CONFIG_DIR` is set when you `add` the job, it is saved too, so that the job reads the same settings.
- **Taking permissions back:** `--deny-tools "Bash(git commit *),Bash(git push *)"` denies these actions even if `--allow-tools`, a settings file or auto mode would allow them. This is most useful with `--unrestricted`, where allow rules meant for interactive use also apply to the unattended run.
  - Patterns match the text of a command, so they prevent accidents but are not a sandbox. `Bash(git commit *)` also stops `cd app && git commit`, but not `git -C app commit` or a script that commits.
  - Tool names are case-sensitive, and Claude Code does not report a name it does not know. Check with `launchjob run` that a rule works if you rely on it.
  - `update` replaces the whole list, and `update <name> --deny-tools ""` removes it.
- **MCP servers:** `--no-mcp` leaves out the MCP servers that `--unrestricted` would start. Without `--unrestricted`, they are left out anyway unless `--allow-tools` names an `mcp__` tool, and that cannot be combined with `--no-mcp`.
- **Limits:** 50 turns by default. Change this with `--max-turns` and `--max-budget-usd`. Costs are Claude Code's own estimates.
- **Follow-up:** the session ID is saved, so `claude --resume <ID>` continues the conversation.
- **Runaway protection:** a scheduled agent cannot add, change or run jobs through `launchjob`. This prevents accidents; it is not a security boundary.

## Troubleshooting

- **Run `launchjob run` once after adding a job.** It uses the same launchd environment as the scheduled runs.
- **`Not logged in`:** Claude Code started by launchd sometimes cannot read its credentials from the keychain. One way around this is to create a token with `claude setup-token` and pass it with `--env CLAUDE_CODE_OAUTH_TOKEN=...`.
- **No notifications:** they are sent through `osascript`, so allow Script Editor under Notifications in System Settings.
- **A run that hangs or times out with no output, or `Operation not permitted`:** background processes cannot read files in Documents, Desktop or Downloads until macOS allows it. This also applies when `~/.claude` or `~/.config/git` is a symlink to dotfiles in one of those folders. If a permission dialog appears during `launchjob run`, allow it. Waiting for the answer counts toward `--timeout`. If none appears, you can add `launchjob` to Full Disk Access under Privacy & Security in System Settings, though that covers the whole Mac. Upgrading or rebuilding launchjob may require granting access again, so `launchjob run` such a job after an upgrade.

## Development

```sh
go test ./...
LAUNCHJOB_E2E=1 go test ./...   # macOS only; registers e2e-* jobs in the real launchd and removes them afterwards
```

### Tests

Prefer tests that would notice a mistake over tests that only run the code:

- **Property tests** (`property_test.go`) state what must hold for every input, and [rapid](https://github.com/flyingmutant/rapid) searches for a counterexample. For example, the next run that `status` shows is when launchd would fire, also when clocks change. Search harder with `go test -run 'Next|At|Plist' . -rapid.checks=10000`.
- **Mutation tests** make small changes to the code, such as `<` to `<=`, and check that some test fails. A mutant that lives points at a missing test, or at code that makes no difference:

```sh
go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.10.1
gremlins unleash                    # the whole module
gremlins unleash --diff origin/main # only the lines you changed
```

CI fails when too few mutants are caught. `launchctl` itself is only exercised by the macOS test above, so mutants there count as not covered.

CI also measures statement coverage, including the binary that the macOS test runs under launchd, and posts it as a comment on the pull request.

rapid is only used by tests. The launchjob binary has no dependencies outside the standard library.

### GitHub Actions

GitHub Actions are locked in `.github/workflows/actions.lock`. After changing a `uses:` line, run `gh actions-lock` ([gh-actions-lock](https://github.com/github/gh-actions-lock)) and commit the result; CI checks it.

### Releases

Every merge to `main` refreshes the notes of the draft release **launchjob (unreleased)**. To cut a release, run the release workflow on `main` with the part of the version to raise:

```sh
gh workflow run release.yml -f bump=patch   # or minor, major
```

It builds the binaries and publishes `v<version>`. [ken-tunc/homebrew-tap](https://github.com/ken-tunc/homebrew-tap) looks for a new release every day, and updates the formula once the new version installs and runs a job on macOS. Run its workflow by hand to update at once.

### Specification in Lean

`lean/` holds a [Lean](https://lean-lang.org) specification of the parts where a mistake would be easy to miss. It proves that:

- **Cron:** for every accepted `--cron` expression, the launchd entries match exactly the times that cron would.
- **One-shot jobs:** an `--at` job starts on schedule at most once, even if the runner, the CLI or the Mac stops at any point, or launchd refuses a replacement.
- **Paused jobs:** a paused job is not loaded, has no runner, and does not come back at login.
- **Manual runs:** `launchjob run` never starts a job that has replaced the one it looked at.

- **Active jobs:** an active job is loaded and comes back at login, unless a command that was changing it is killed or fails halfway (also by a logout or power loss), or launchd refuses to load both a new version and the old one. Whatever went wrong before, an `add` or `resume` that succeeds makes it true again.

All but the first hold however many commands change the same job at once.

The proofs are about a model of the Go code. `spec_test.go` checks that the two agree on random cron expressions and random sequences of commands, some of them at the same time, crashes and reboots:

```sh
(cd lean && lake build --wfail)   # needs elan, the Lean toolchain manager
LAUNCHJOB_SPEC="$PWD/lean/.lake/build/bin/spec" go test -count=1 -run MatchesSpec .   # -count=1: Go would cache the result
```

`update` is not part of the model; ordinary tests cover it. launchd itself is assumed to behave as described at the top of `lean/LaunchJob/Lifecycle.lean`. Daylight saving and the displayed next run are not covered.
