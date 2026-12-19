# agent-trail

AI エージェント（Claude Code、Codex など）のセッションが作った Issue と commit を、そのセッション ID と結び付けてローカルの JSONL に記録する小さなツールです。「この Issue／commit はどのセッションで作られたか」を後から辿るために使います。

[Lumiqot](https://github.com/lumiqo/lumiqot-linux) は `~/.local/bin/gh`、`~/.local/bin/gt` をこのリポジトリのランチャーにしています。見慣れない `gh` / `gt` を見つけて確認しに来た方は、以下と [launcher/agent-trail-cli](launcher/agent-trail-cli) を読めば全体が分かります。

- **動作は変えません。** 実 CLI と git に同じ引数・入出力・終了コードをそのまま渡します。引数、出力、commit、メッセージは書き換えません。
- **外部へ送信しません。** 記録先は `AGENT_TRAIL_EVENTS` で指定したローカルファイルだけです。未指定なら何も記録しません。
- **迂回・削除できます。** `AGENT_TRAIL_DISABLE=1` を付けると記録処理を通りません。ランチャーは実 CLI を直接 exec し、hook はリポジトリ自身の hook だけを実行します。

| 構成要素 | 役割 |
| --- | --- |
| [launcher/agent-trail-cli](launcher/agent-trail-cli) | `gh` / `gt` として置く bash ランチャー。実 CLI の場所を決めて `agent-trail` を exec します |
| `agent-trail`（このディレクトリの Go プログラム） | 実 CLI を起動し、Issue 作成だけを観測します。`git-hook` サブコマンドで commit を記録します |
| [hooks/](hooks/) | グローバル `core.hooksPath` 用ディレクトリ。全 hook 名が [hooks/agent-trail-hook](hooks/agent-trail-hook) へのリンクです |

Go 1.22 以上と標準ライブラリだけでビルドできます。

```sh
go test ./...
go build -o agent-trail .
```

## 記録先とセッション ID

`AGENT_TRAIL_EVENTS`（なければ従来の `SESSIONDEX_EVENTS`）に指定した通常ファイルへ 1 件 1 行の JSON を追記します。新規作成時は 0600、親ディレクトリは作成しません。シンボリックリンクは出力先に使えません。セッション識別子やローカルパスを含むため、自分だけがアクセスできる場所を指定してください。

session_id は空でない `LUMIQOT_SESSION_ID`、`CLAUDE_CODE_SESSION_ID`、`CODEX_THREAD_ID`、`CODEX_SESSION_ID` の順に選択します。session_provider は `LUMIQOT_SESSION_PROVIDER` を優先し、個別 ID から補う場合は claude または codex です。session_host は `LUMIQOT_SESSION_HOST` です。不明な値は空文字になります。host と cwd は実行時のホスト名と作業ディレクトリ、time は記録時刻（UTC、RFC 3339）です。

## gh / gt ランチャー

ランチャーを `gh`、`gt` という名前で置き、同じディレクトリに `agent-trail` を置きます。呼び出し名に応じて実 CLI を選びます。

| 呼び出し名 | 実 CLI（絶対パスで上書き可） |
| --- | --- |
| gh | `AGENT_TRAIL_REAL_GH`、既定 `/usr/bin/gh` |
| gt | `AGENT_TRAIL_REAL_GT`、既定 `~/.local/share/lumiqot/worker/managed-gitea/bin/gt` |

従来の `SESSIONDEX_REAL_GH` / `SESSIONDEX_REAL_GT` も読みます。PATH は再検索しません。ランチャーやプログラム自身を指す指定は拒否します。

```sh
bin="$(mktemp -d)"
go build -o "$bin/agent-trail" .
cp launcher/agent-trail-cli "$bin/"
ln -s agent-trail-cli "$bin/gh"
ln -s agent-trail-cli "$bin/gt"
export AGENT_TRAIL_EVENTS="$bin/events.jsonl"
"$bin/gh" --version
```

観測対象の呼び出し例です。**実行すると実際に起票します**。自動テストは偽の CLI だけを使用します。

```sh
LUMIQOT_SESSION_ID=example "$bin/gh" issue create -R OWNER/REPO -t 'Title' -b 'Body'
LUMIQOT_SESSION_ID=example "$bin/gt" --no-input issue create -R OWNER/REPO --title=Title --json url
```

### 観測条件

- 記録先とセッション ID が両方ある場合だけ、issue create（別名 issue new を含む）を観測します。gh はタイトルと本文指定（-b / --body または -F / --body-file、標準入力の - も可）、gt はタイトルまたは --no-input が必要です。-R / --repo などの位置や短縮形、等号形式を考慮します。
- 対話の可能性がある呼び出し、エディタ、ブラウザ、--interactive、--dry-run、未知のフラグ、通常のコマンドは exec で直接実行します。引数・環境・作業ディレクトリ・標準入出力を引き継ぎます。
- 観測時だけ stdout がパイプになり、端末判定が変わることがあります。出力を逐次転送し、stdin と stderr は直接継承します。HUP、INT、QUIT、TERM、USR1、USR2 を子へ転送します。プロセスグループ宛てのシグナルは子にも直接届く場合があります。
- 通常は単独行の HTTP(S) Issue URL を採用します。gt（gitea.dev/cli の 9cf7d40f729c で確認）は通常 stdout に URL を出し、--json ではトップレベルの url を選べます。--jq '.url' も対象です。CSV、任意の jq 式、異なる URL が複数ある通常出力、4 MiB を超える出力は記録しません。本文やエラーメッセージから URL を推測しません。
- 起票後の添付やプロジェクト追加だけが失敗する場合もあるため、通常終了なら非ゼロでも URL が出ていれば記録します。シグナル終了時は記録しません。記録失敗は無視し、実 CLI の終了結果を返します。

```json
{"session_id":"example","session_provider":"codex","session_host":"agent","host":"worker","cwd":"/work/repo","time":"2026-12-15T01:02:03Z","cli":"gh","action":"issue.create","issue_url":"https://github.com/owner/repo/issues/42"}
```

## git hook

`hooks/` をグローバルの `core.hooksPath` にし、`hooks/` の親ディレクトリに `agent-trail` を置きます（別の場所なら `AGENT_TRAIL_BIN` で指定）。

```sh
git config --global core.hooksPath /path/to/hooks
```

- どの hook も、まずリポジトリ自身の `.git/hooks/NAME` を同じ引数・入力で実行し、その終了コードを返します。グローバル `core.hooksPath` を設定するとリポジトリの hook は通常無効になるため、その代わりです。`pre-commit` などで commit を止める動作もそのまま残ります。
- `post-commit` では、セッション ID がある場合だけ `git.commit` を記録します。人の commit は記録しません。
- `post-rewrite`（amend、rebase）では、置き換え前後の対応を `git.rewrite` としてセッション ID の有無に関係なく記録します。push 前の rebase などで hash が変わっても、記録した commit を最終的な commit まで辿れます。`patch_id`（`git patch-id --stable`）でも内容から照合できます。
- 記録処理の出力は捨て、失敗は無視します。

```json
{"session_id":"s1","session_provider":"claude","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:02:03Z","cli":"git","action":"git.commit","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<sha>","patch_id":"<sha>"}
{"session_id":"","session_provider":"","session_host":"","host":"worker","cwd":"/work/repo","time":"2026-12-19T01:05:00Z","cli":"git","action":"git.rewrite","repo":"/work/repo","remote":"https://github.com/owner/repo.git","ref":"refs/heads/main","commit":"<new sha>","old_commit":"<old sha>","rewrite":"rebase"}
```

remote は `origin` の push URL で、URL に含まれる認証情報は除きます。

### 制限

- リポジトリ自身が `core.hooksPath` を設定している場合（husky など）は、そちらが優先され記録されません。
- libgit2 や JGit など、hook を実行しない実装での commit は記録されません。
- `reference-transaction`、`post-index-change` は頻繁に呼ばれるため、`push-to-checkout`、`proc-receive` は存在するだけで Git の動作が変わるため、`hooks/` に含めていません。グローバル `core.hooksPath` 設定中は、リポジトリ側のこれらの hook は実行されません。
