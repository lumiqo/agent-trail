# agent-trail

A small tool that records which AI agent session (Claude Code, Codex, ...) created an issue or a commit, by appending the session ID to a local JSONL file. Use it to find out later which session an issue or commit came from.

[Lumiqot](https://github.com/lumiqo/lumiqot-linux) installs the launcher from this repository as `~/.local/bin/gh` and `~/.local/bin/gt`. If you came here to check an unfamiliar `gh` / `gt`, this README and [launcher/agent-trail-cli](launcher/agent-trail-cli) explain everything it does.

- **It does not change behavior.** The real CLI and Git get the same arguments, input, output and exit status. Arguments, output, commits and messages are never rewritten.
- **It sends nothing anywhere.** Records go only to a local file: `AGENT_TRAIL_EVENTS`, or `~/.local/state/agent-trail/events.jsonl` when that directory exists. Without either, nothing is recorded.
- **It can be bypassed or removed.** With `AGENT_TRAIL_DISABLE=1`, the launcher execs the real CLI directly and the hooks only run the repository's own hooks.

| Component | Role |
| --- | --- |
| [launcher/agent-trail-cli](launcher/agent-trail-cli) | Bash launcher installed as `gh` / `gt`. Picks the real CLI and execs `agent-trail`. |
| `agent-trail` (the Go program in this directory) | Runs the real CLI and observes issue creation only. The `git-hook` subcommand records commits. |
| [hooks/](hooks/) | Directory for a global `core.hooksPath`. Every hook name links to [hooks/agent-trail-hook](hooks/agent-trail-hook). |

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

Set `hooks/` as the global `core.hooksPath` and place `agent-trail` in the parent directory of `hooks/` (or point `AGENT_TRAIL_BIN` to it).

```sh
git config --global core.hooksPath /path/to/hooks
```

- Every hook first runs the repository's own `.git/hooks/NAME` with the same arguments and input, and returns its exit status. A global `core.hooksPath` would otherwise disable those hooks; hooks such as `pre-commit` can still stop a commit.
- `post-commit` records `git.commit` only when a session ID is present. Commits made by people are not recorded.
- `post-rewrite` (amend, rebase) records the old-to-new mapping as `git.rewrite`, with or without a session ID, so a recorded commit can be followed to the commit that is eventually pushed even after a rebase changes its hash. `patch_id` (`git patch-id --stable`) also allows matching by content.
- The recorder's output is discarded and its failures are ignored.

```json
{"session_id":"s1","session_provider":"claude","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:02:03Z","cli":"git","action":"git.commit","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<sha>","patch_id":"<sha>"}
{"session_id":"","session_provider":"","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:05:00Z","cli":"git","action":"git.rewrite","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<new sha>","old_commit":"<old sha>","rewrite":"rebase"}
```

`remote` is the push URL of `origin`, with any credentials in the URL removed.

### Limitations

- A repository that sets its own `core.hooksPath` (husky, for example) overrides the global one, and its commits are not recorded.
- Commits made by implementations that do not run hooks, such as libgit2 or JGit, are not recorded.
- `reference-transaction` and `post-index-change` run very often, and `push-to-checkout` and `proc-receive` change Git's behavior just by existing, so they are not in `hooks/`. While the global `core.hooksPath` is set, a repository's own hooks with these names do not run.
