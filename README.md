# asmeta

A command line tool with no screen of its own: it works out what each checkout
or herdr workspace is about, and why its Claude Code session stopped, for a
sidebar to show. Herdr Desktop's reads the files it writes; in herdr's terminal
UI it fills the Space rows. There each space gets two rows: the descriptor on top, then
the ticket (and the state code of a Linear one, `prog`), the PR
with its state, the Claude session of the space and the parent ticket. The PR
reads `pr#123`, then its state (`draft`, `merged`, `closed`; for an open PR
its review: `approved`, `changes requested`, `review`) and what stands in
its way while open (`conflicts`, `ci failed`, `ci pending`), so a row says
`pr#123 approved` or `pr#123 review, ci failed`. A space whose branch
has no PR but which an aswork worker names (`$harness_ref` = `KEY#ID`) shows
the PR of that deliverable's branch, read from the task's `TASK.md`. Failing
both, a Linear ticket shows the PR Linear links to it in the space's repo, and
failing that a space with a ticket shows a PR of its repo opened from another branch
that names the ticket (an agent's `coder/syf2-6373-...` for a space on
`SYF2-6373`). The ticket is the one the branch names;
a branch with no key takes the one the aswork lineage records for that
worktree. Inside each repo,
linked worktrees are sorted by parent ticket, ticket and PR number, so the
subtasks of one parent end up next to each other.

The descriptor is a 3 to 5 word summary of the work's title, written by
`claude -p` (Haiku) and cached until that title changes. The title is the
PR's, the ticket's and the aswork task's; a space with none of them is summed
up from the heading of its `HANDOFF.md`, else from the first prompt of its
first Claude Code session, else from its commits. Until the descriptor
exists, or without `claude`, the row shows the PR title, then the Jira
summary, then the task title, then the workspace label.

An aswork coordinator space (a workspace whose pane sits in a task directory,
`~/.claude/work/<KEY>/`) has no checkout; instead of a bare label its rows
say `<task title>` on top, then the deliverables summary
(`3 deliverables · monorepo-front +1`), the parent task and, when the key is a Jira
ticket (or the task links to a GitHub issue), the ticket styled like any other.

## Install

Runs on macOS and Linux. It needs `git` and, for the PRs, the GitHub CLI
(`gh`). `claude` is optional (the AI descriptor), and so is herdr.

Every release has one binary per platform, `asmeta-<darwin|linux>-<arm64|amd64>`:

```bash
mkdir -p ~/.local/bin
curl -fL -o ~/.local/bin/asmeta \
  https://github.com/asumaran/asmeta/releases/latest/download/asmeta-darwin-arm64
chmod +x ~/.local/bin/asmeta
```

With Go, `go install github.com/asumaran/asmeta@latest` does the same. In a
checkout, `scripts/fetch-binary.sh` leaves the binary in `./asmeta`: it
downloads the release on top of `CHANGELOG.md`, or builds from source where
there is none (`ASMETA_BUILD_FROM_SOURCE=1` always builds).

Nothing runs by itself. Two entries feed Herdr Desktop:

- `asmeta --hook`, as an async command hook of Claude Code, keeps why each
  session stopped (see `$stop` below).
- `asmeta --folders <dir>...` keeps the tickets, PRs and descriptors of those
  checkouts (below).

The Space tokens are for the sidebar of herdr's terminal UI: `asmeta --all`
publishes them for every workspace of the running server and
`asmeta <workspace id>` for one. asmeta used to be a herdr plugin that did this on
herdr's events; it no longer is one.

PRs are looked up for every workspace at once, in one GitHub query per
refresh, and kept in `prs.json` in the state directory
(`~/.local/state/herdr/plugins/asumaran.asmeta`, or `HERDR_PLUGIN_STATE_DIR`). asgoto,
asgotoissues and asgotopr read that file, so the sidebar and the pickers show
the same PRs in the same state. A checkout whose `origin` is a fork finds its
PRs in the `upstream` remote.

With more than one `gh` account, `~/.config/gh-accounts` (one `<org> <account>`
line per org, `default` for the rest; `GH_ACCOUNTS_MAP` points elsewhere) maps
each org to the account that sees it: the refresh runs one query per account
with that account's token (`gh auth token -u`), so the active account no
longer decides what the sidebar sees. Without the file, everything runs as the
active account, as before. A rate limit backs off only its own account.

Descriptors are written in English. `~/.config/asmeta/languages`
(`ASMETA_LANG_MAP` points elsewhere) sets another language per owner of the
workspace's repo, one `<owner> <language>` line each, with `default` for the
rest:

```
# owner  language
acme     Spanish
default  English
```

The owner is the one the repo's PRs are opened in: the `upstream` of a fork,
else the `origin`. The file is read on every run, so a change needs no
restart; the descriptors of the workspaces it affects are written again on
their next refresh.

`$stop` says why the Claude agent of a space stopped, which herdr's own state
does not: `working`, `waiting: <what>` (a background task or a cron will wake
it), `needs you: <question>` (a question, a permission or a plan needs you),
`cut off` (an API error) or `stopped: not checked`. `$stop_kind` is the same as a
word: `working`, `waiting`, `user`, `failed`, `stopped`. With several agents in
a space the most urgent one shows. It needs `asmeta --hook` as an async command
hook in Claude Code's `settings.json`, for `UserPromptSubmit`, `PreToolUse`,
`PostToolUse`, `PostToolUseFailure`, `PermissionRequest`, `Notification`, `Stop`,
`StopFailure` and `SessionEnd`; without the hooks both tokens stay empty.

The hook needs `HERDR_ENV=1` and `HERDR_PANE_ID`. In a Herdr Desktop terminal
that is `hc:<terminal>`: herdr is not called, and the state goes to
`turns/desktop-<terminal>:p1.json` in `~/.local/state/herdr-desktop` (or
`HERDR_PLUGIN_STATE_DIR`), as `{"kind", "text", "at", ...}` with the kinds
above. The id `desktop-<terminal>:p1` names the same terminal.

With `on` in `~/.config/asmeta/pending`, `stopped: not checked` becomes
`pending: <first> (+N)` or `stopped: nothing known pending` a few seconds after
the stop: Claude Haiku reads the end of the session, with that session's own
account, and lists what is left; the pull request and the ticket correct it (a
merged PR drops its items, a failed CI comes first). It is off by default
because the list is not good enough yet: `asmeta --pending-eval` compares it
with what the agent really answered in past sessions that asked "¿qué falta
hacer aquí?", and the first item was right in 44% of 50.

To show the tokens, reference them in the sidebar rows of
`~/.config/herdr/config.toml`: `$title`, `$desc`, `$ticket`, `$ticket_state` and `$ticket_state_name` (the state of the ticket in Linear or Jira: its code, `prog`, and its name, `In Progress`), `$ticket_state_linear` and `$ticket_state_jira` (that name again, set only for a ticket of that tracker: herdr caps the color rules of one token at 16, so each tracker gets its own), `$ticket_priority` (its Linear or Jira priority, `High`; empty for none), `$sep` (a rule on linked worktrees only, for a closing row; `ASMETA_SEPARATOR` replaces or, empty, removes it), `$pr_num`, `$pr_status` and `$pr_checks` (`$pr` in parts: `pr#12`, `draft` or `open`, `conflicts, ci failed`), `$coder` (a robot glyph, from Nerd Fonts, on a space with a ticket whose branch or shown PR is the Coder bot's, a head branch ending in `-coder`; `ASMETA_CODER_MARK` replaces or, empty, removes it), `$ticket_url`
(the Linear issue or the Jira browse URL), `$parent`, `$pr` (the whole
`pr#123 approved, ci failed`), `$pr_state` (the state word alone), `$pr_url`
(the URL of that PR), `$ref`, `$harness`, `$harness_ref`, `$session` (the
first 8 characters of the Claude session id of the space's `claude` agent,
the most recently active one when there are several), `$session_id` (the
whole id), `$stop` and `$stop_kind` (above), and `$gone` ("deleted" on a space whose linked worktree was
removed; the rest of its row is kept as last published, the session cleared,
with the ticket and PR recovered from local files when missing). The last
published set of each space is also in `published/<workspace id>.json` of the
state directory, for other tools to read.

`asmeta --folders <dir>...` is for checkouts no workspace is open on: it
refreshes the tickets and PRs of those directories and writes the descriptor of
each linked worktree to `folders/<hex>.json` in the state directory, as
`{"path", "branch", "desc", "ticket"}`. `<hex>` is the SHA-256 of the path
`git rev-parse --show-toplevel` prints. `desc` is empty while there is nothing
to sum up or the model failed, unless the same branch already had one, which
stays. It is about `branch`: ignore it when the checkout is on another one.

## Jira

Parent tickets and summaries come from Jira, using the stacks in
`~/.claude/asdev.local.md` (YAML front matter, `stacks.<name>.jira` with
`base_url`, `email`, `api_token_env`, and optionally `type: server`,
`username` and `default_project`). The credential comes from `~/.netrc` for
the Jira host, else from the environment variable named in `api_token_env`.
Without that file, Jira is skipped. `ASDEV_CONFIG` points at another file.

## Linear

The tickets of a repo whose `origin` org belongs to a stack with a `linear:`
block (and `github.org`/`orgs`) come from Linear instead: title (what the
descriptor sums up), state, parent, URL and the PRs Linear's GitHub
integration attached. It reads the GraphQL API with a personal API key
(Linear: Settings > Security & access > Personal API keys, read-only is
enough) in `LINEAR_API_KEY`, which asmeta also reads from `~/.secrets`. One
query per refresh asks every stale ticket; answers are cached in
`linear/<KEY>.json`. Without the key Linear is off and those tickets go
through Jira as before.

State codes: `tri` (triage), `blog` (backlog), `todo` (unstarted), `prog`
(started), `rev` (started, named like a review), `done` (completed), `canc`
(canceled, duplicate).

## Settings

Environment variables, all optional:

| Variable | Default | Meaning |
|---|---|---|
| `ASMETA_FOCUS_THROTTLE_SECONDS` | `120` | minimum time between focus refreshes of one workspace |
| `ASMETA_SUMMARY_TTL_SECONDS` | `21600` | how long a cached Jira summary is kept |
| `ASMETA_JIRA_STATE_TTL_SECONDS` | `600` | how long a cached Jira status and priority are kept |
| `ASMETA_LINEAR_TTL_SECONDS` | `600` | how long a cached Linear ticket is kept (`--force` ignores it) |
| `ASMETA_REGROUP` | `1` | `0` leaves the worktree order alone |
| `ASMETA_CLAUDE_BIN` | `claude` on `PATH` | the CLI used for descriptors |
| `ASMETA_LANG` | English | the language descriptors are written in (`Spanish`, `Português`...) for owners the language map does not cover |
| `ASMETA_LANG_MAP` | `~/.config/asmeta/languages` | the language map: a descriptor language per repo owner |
| `ASMETA_TICKET_KEYS` | unset | comma-separated project keys recognized in lower-case branch names |

## License

MIT
