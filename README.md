# agent-trail

A small tool that records which AI agent session (Claude Code, Codex, ...) created an issue or a commit, by appending the session ID to a local JSONL file. Use it to find out later which session an issue or commit came from. It also records mise tasks and just recipes while they run, whoever runs them, so you can see later whether one is still running and what it printed ([taskdex](https://github.com/lumiqo/taskdex) reads these records).

[Lumiqot](https://github.com/lumiqo/lumiqot-linux) installs the launcher from this repository as `~/.local/bin/gh`, `gt`, `mise` and `just`. If you came here to check an unfamiliar `gh`, `gt`, `mise` or `just`, this README and [launcher/agent-trail-cli](launcher/agent-trail-cli) explain everything it does.

- **It does not change behavior.** The real CLI and Git get the same arguments, input, output and exit status. Arguments, output, commits and messages are never rewritten.
- **It sends nothing anywhere.** Records go only to local files: `AGENT_TRAIL_EVENTS`, or `~/.local/state/agent-trail/events.jsonl` when that directory exists, and for task runs `AGENT_TRAIL_RUNS`, or `~/.local/state/agent-trail/runs/` when that directory exists. Without them, nothing is recorded.
- **It can be bypassed or removed.** With `AGENT_TRAIL_DISABLE=1`, the launcher execs the real CLI directly and the hooks record nothing.

| Component | Role |
| --- | --- |
| [launcher/agent-trail-cli](launcher/agent-trail-cli) | Bash launcher installed as `gh` / `gt` / `mise` / `just`. Picks the real CLI and execs `agent-trail`. |
| `agent-trail` (the Go program in this directory) | Runs the real CLI, observes issue creation and records task runs. The `git-hook` subcommand records commits, and `run` records any command. |

It builds with Go 1.22 or newer and the standard library only.

```sh
go test ./...
go build -o agent-trail .
```

## Events file and session ID

Records are appended, one JSON object per line, to the regular file named by `AGENT_TRAIL_EVENTS` (or the older `SESSIONDEX_EVENTS`). When neither is set, the file is `$XDG_STATE_HOME/agent-trail/events.jsonl` (by default `~/.local/state/agent-trail/events.jsonl`), but only if that `agent-trail` directory already exists, so creating the directory turns recording on and removing it turns recording off. A new file is created with mode 0600; parent directories are not created. Symbolic links are refused. Records contain session IDs and local paths, so choose a location only you can access.

`session_id` is the first non-empty value of `LUMIQOT_SESSION_ID`, `CLAUDE_CODE_SESSION_ID`, `CODEX_THREAD_ID` and `CODEX_SESSION_ID`. `session_provider` is `LUMIQOT_SESSION_PROVIDER`, or `claude` / `codex` when the ID comes from a tool-specific variable. `session_host` is `LUMIQOT_SESSION_HOST`. Unknown values are empty strings. `host` and `cwd` are the host name and working directory at run time, and `time` is when the record was made (UTC, RFC 3339).

## gh / gt launcher

Install the launcher under the names `gh` and `gt`, with `agent-trail` in the same directory. The name it is invoked as selects the real CLI.

| Invoked as | Real CLI (override with an absolute path) |
| --- | --- |
| gh | `AGENT_TRAIL_REAL_GH`, default `/usr/bin/gh` |
| gt | `AGENT_TRAIL_REAL_GT`, default `~/.local/share/lumiqot/worker/managed-gitea/bin/gt` |

The older `SESSIONDEX_REAL_GH` / `SESSIONDEX_REAL_GT` are also read. `PATH` is not searched. A real CLI that points back to the launcher or the program itself is refused.

```sh
bin="$(mktemp -d)"
go build -o "$bin/agent-trail" .
cp launcher/agent-trail-cli "$bin/"
ln -s agent-trail-cli "$bin/gh"
ln -s agent-trail-cli "$bin/gt"
export AGENT_TRAIL_EVENTS="$bin/events.jsonl"
"$bin/gh" --version
```

Examples of observed calls. **Running them really creates issues.** The automated tests use a fake CLI only.

```sh
LUMIQOT_SESSION_ID=example "$bin/gh" issue create -R OWNER/REPO -t 'Title' -b 'Body'
LUMIQOT_SESSION_ID=example "$bin/gt" --no-input issue create -R OWNER/REPO --title=Title --json url
```

### What is observed

- Only `issue create` (including the alias `issue new`) is observed, and only when both an events file and a session ID are present. gh needs a title and a body (`-b` / `--body` or `-F` / `--body-file`, including `-` for stdin); gt needs a title or `--no-input`. Flag positions, short forms and `=` forms such as `-R` / `--repo` are handled.
- Calls that may be interactive, open an editor or browser, use `--interactive`, `--dry-run` or unknown flags, and all other commands are run directly with exec, inheriting arguments, environment, working directory and standard streams.
- When observed, stdout becomes a pipe, which can change terminal detection. Output is forwarded as it arrives; stdin and stderr are inherited directly. HUP, INT, QUIT, TERM, USR1 and USR2 are forwarded to the child. Signals sent to the process group may also reach the child directly.
- Normally a single-line HTTP(S) issue URL is taken. gt (checked with gitea.dev/cli 9cf7d40f729c) prints the URL to stdout, and `--json` can select the top-level `url`; `--jq '.url'` is also supported. CSV, other jq expressions, plain output with several different URLs, and output over 4 MiB are not recorded. URLs are never guessed from bodies or error messages.
- Because a follow-up step such as an attachment or project assignment can fail after the issue is created, a URL in the output of a normal exit is recorded even with a non-zero status. Nothing is recorded when the CLI is killed by a signal. Recording failures are ignored, and the real CLI's exit status is returned.

```json
{"session_id":"example","session_provider":"codex","session_host":"agent","host":"worker","cwd":"/work/repo","time":"2026-12-15T01:02:03Z","cli":"gh","action":"issue.create","issue_url":"https://github.com/owner/repo/issues/42"}
```

## Git hooks

Define two hooks in the global Git configuration. This needs Git 2.54 or newer; older versions ignore the settings without a message, and nothing is recorded.

```sh
git config --global hook.agent-trail-commit.event post-commit
git config --global hook.agent-trail-commit.command '/path/to/agent-trail git-hook post-commit'
git config --global hook.agent-trail-rewrite.event post-rewrite
git config --global hook.agent-trail-rewrite.command '/path/to/agent-trail git-hook post-rewrite'
```

- Both hooks skip repositories rooted at `/tmp` or anywhere below it.
- Git runs these in addition to the repository's own hooks. `core.hooksPath` is not used, so `.git/hooks`, tools that install hooks there (`git lfs install`, pre-commit) and repositories with their own `core.hooksPath` (husky) work as usual and are recorded too.
- To bypass recording for one command, set `AGENT_TRAIL_DISABLE=1`. To turn it off, set `hook.agent-trail-commit.enabled` and `hook.agent-trail-rewrite.enabled` to `false`, globally or in one repository.
- `post-commit` records `git.commit` only when a session ID is present. Commits made by people are not recorded.
- `post-rewrite` (amend, rebase) records the old-to-new mapping as `git.rewrite`, with or without a session ID, so a recorded commit can be followed to the commit that is eventually pushed even after a rebase changes its hash. `patch_id` (`git patch-id --stable`) also allows matching by content.
- The recorder's output is discarded and its failures are ignored.

```json
{"session_id":"s1","session_provider":"claude","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:02:03Z","cli":"git","action":"git.commit","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<sha>","patch_id":"<sha>"}
{"session_id":"","session_provider":"","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:05:00Z","cli":"git","action":"git.rewrite","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<new sha>","old_commit":"<old sha>","rewrite":"rebase"}
```

`remote` is the push URL of `origin`, with any credentials in the URL removed.

### Limitations

- Commits made by implementations that do not run hooks, such as libgit2 or JGit, are not recorded.

## Task runs (mise / just / agent-trail run)

Install the launcher as `mise` and `just` too. The real CLI is `AGENT_TRAIL_REAL_MISE` / `AGENT_TRAIL_REAL_JUST` (an absolute path), or else the first `mise` / `just` in `PATH` that is not the launcher itself. When there is none, the launcher prints `mise: command not found` and exits with 127.

Recording is on when `AGENT_TRAIL_RUNS` names an existing directory, or when `$XDG_STATE_HOME/agent-trail/runs` (default `~/.local/state/agent-trail/runs`) exists. Runs are recorded with or without a session ID, so commands people run are recorded too.

- Recorded: `mise run`, `mise r` and `mise tasks run|r` (global flags such as `-C` may come first), and every `just` call that runs recipes. The `mise TASK` shorthand is not recorded, so that new mise subcommands are never mistaken for tasks. just calls that only show information (`--list`, `--show`, `--summary`, `--dump`, `--evaluate`, `--choose`, `--edit`, `--fmt`, `--init`, `--variables`, `--completions`, `--changelog`, `--groups`, `--help`, `--version`, `--man`, `--request`, `--usage`) and all other mise commands are run directly with exec.
- `agent-trail run [--source NAME] [--task NAME] [--tty auto|always|never] -- COMMAND [ARGS...]` records any command the same way. `COMMAND` is looked up in `PATH`. taskdex uses it for `taskdex run`. Without a runs directory it execs the command directly.

### What a run looks like

Each run gets a directory `runs/<run id>/` (mode 0700). The run ID is the start time and a random suffix, such as `20261220T050102Z-1a2b3c4d`, so names sort by start time.

| File | Content |
| --- | --- |
| `run.json` | State, written before the command starts and replaced atomically when it ends. |
| `output.log` | Everything the command printed, as raw bytes, including colors and other terminal control sequences. Read it in a terminal with `cat` or `less -R`, or follow it with `tail -f`. |
| `lock` | Locked with `flock` by the recorder for as long as it lives. |

```json
{"version":1,"run_id":"20261220T050102Z-1a2b3c4d","source":"mise","task":"build","argv":["mise","run","build"],"cwd":"/work/repo","directory":"/work/repo","host":"worker","session_id":"s1","session_provider":"claude","session_host":"","pid":4242,"pgid":4242,"recorder_pid":4241,"tty":false,"started_at":"2026-12-20T05:01:02Z","ended_at":"2026-12-20T05:02:03Z","exit_status":0}
```

- **Running or not**: a run is running while its `lock` cannot be locked (`flock -n` fails). The lock is released by the kernel when the recorder exits for any reason, so a run whose `lock` is free and whose `run.json` has no `ended_at` was cut short, for example by `SIGKILL`. Process IDs are not used for this.
- `source` is `mise`, `just`, or the `--source` given to `agent-trail run` (default `command`). `task` is the first task or recipe name in the arguments, when it can be told (empty for a default task). `directory` is where the runner starts: `-C` / `--cd` for mise, `-d` / `--working-directory` or the directory of `--justfile` for just, else `cwd`.
- When it ends, `exit_status` is set, or `signal` (such as `SIGTERM`) when the command was killed by a signal. `error` is set when the command could not be started (exit status 127 or 126). `truncated` is set when the output passed 64 MiB; the rest is not logged but still forwarded.
- `pid` is the command's process ID and `recorder_pid` the recorder's. `pgid` is set when the command leads its own process group (see below); it is then equal to `pid`. To stop a run, send a signal to `recorder_pid` while the run's `lock` is held: the recorder passes it on and records how the run ended. `taskdex stop` does this.
- `parent_run_id` links a run started from inside another run, such as a `mise run` inside a task. The command gets its own ID in `AGENT_TRAIL_RUN_ID`.
- With a session ID, one `task.run` line with `run_id` is also appended to the events file.
- Finished runs older than 14 days (`AGENT_TRAIL_RUNS_KEEP_DAYS`) are removed when a new run starts.

Output can contain secrets. Directories are created with mode 0700 and files with 0600, and symbolic links are refused.

### Terminal or pipes

`AGENT_TRAIL_TTY` (or `--tty`) chooses how the command is connected:

| Mode | The command gets |
| --- | --- |
| `auto` (default) | A pseudo-terminal when standard input and output are terminals and the caller is in the foreground, otherwise pipes. This keeps what the command sees: colors and progress bars for people, plain pipes for agents. |
| `always` | A pseudo-terminal, for commands that only work on one. Input is passed through and ends with an end-of-file character; it is not echoed, and line endings are left as written. |
| `never` | Pipes. |

- With pipes, standard output and error stay separate and go where they would have gone; both are also written to `output.log` in the order they arrive. Standard input is inherited directly.
- With a pseudo-terminal, output and errors are one stream, as on any terminal. The caller's terminal is put in raw mode while the command runs and is restored afterwards, its size is passed on when it changes, and the command runs in its own session. Ctrl-C reaches the command as on a normal terminal; Ctrl-Z stops the command but does not return to the shell, as with `script(1)`.
- HUP, INT, QUIT, TERM, USR1 and USR2 sent to the recorder are forwarded to the command, and the recorder exits with the command's status, or by the same signal.
- The command leads its own process group with a pseudo-terminal, and with pipes when the recorder has no controlling terminal (as when an agent runs it). Forwarded signals then go to the whole group, so processes the command started, such as the task a runner starts or a server left in the background, stop with it. With pipes, the command is also killed when the recorder dies, so a `SIGKILL` sent to the caller's process group still reaches it. With pipes on a terminal, the command stays in the caller's process group so it can still read from the terminal, and signals go to the command alone.
- A process the command leaves behind, such as a server started in the background, can keep the output open after the command exits. After 200 ms the recorder hands that output to a detached `agent-trail drain` process and exits, so the caller is not kept waiting and the background process keeps its output, which also keeps going to `output.log`.

### Limitations

- A shell where `mise activate` defines a `mise` function calls the real mise by its absolute path, so tasks run from that shell are not recorded. mise shims are not affected either way.
- Tasks that mise or just run without going through the launcher (for example task dependencies run inside one `mise run`) are part of that one run.
