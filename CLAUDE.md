# CLAUDE.md

Guidance for working in this repository.

## What this is

`asmeta` is a standalone command with no screen. Two entries feed Herdr Desktop,
neither needing herdr: Claude Code runs `asmeta --hook` from its own hooks, and
the app's sidebar (the user's dotfiles) runs `asmeta --folders`.

It was a herdr plugin until v0.17.0. The manifest is gone, so nothing runs on
herdr's events (server startup, `workspace.created`, `worktree.opened`,
`workspace.focused`, `workspace.renamed`, `pane.agent_status_changed`) any
more, but the code that handles them stays and works by hand against a
running server (`asmeta --all`): it reports Space sidebar tokens for each
workspace (`$title`, `$desc`, `$ticket`, `$ticket_state`, `$ticket_state_name`, `$ticket_state_linear`, `$ticket_state_jira`, `$ticket_priority`, `$ticket_url`, `$sep`, `$pr_num`, `$pr_status`, `$pr_checks`, `$coder`,
`$parent`, `$pr`, `$pr_state`, `$pr_url`, `$ref`, `$harness`, `$harness_ref`,
`$session`, `$session_id`, `$gone`, `$stop`, `$stop_kind`), then sorts each repo's linked worktrees by parent ticket, ticket and
PR. It is part of the `as` family of tools (asgoto, asgotopr,
asgotoissues...); asgoto searches its `$desc` token.

It started as a bash script in the user's dotfiles; the Go port kept its
behavior byte for byte (the same tokens, the same state files), checked by
running both against the same session. The AI descriptor has since moved on
from the bash prompt and keys (`promptVersion` 2).

## Stack & layout

- Go, single module, one static binary, no TUI. Only dependency: `yaml.v3`
  (through `asdevconfig.go`).
- `main.go`: CLI (`<workspace_id>`, `--all`, `--force`, `--regen`, `--prs`,
  `-version`), `collect` (what a workspace is: checkout, branch, ticket, PR from
  the shared cache, Jira), `describe`, `publish` (`workspace report-metadata`),
  `workspaceFromEnv`, `loadSecrets`.
- `prfetch.go`: the writer of the shared PR cache (`prs.json`, format and
  merge in the shared `prshare.go`): `collectPairs` (origin, upstream for a
  fork, branch of every workspace), `prQuery` (one aliased GraphQL query,
  values as variables, up to 100 branches; asks state, draft, reviewDecision,
  mergeable and the head commit's statusCheckRollup), `fetchPRs` (pairs grouped per gh
  account by the org→account map, one query per account with that account's
  token, partial answers per repo, the newest open PR of our head, actionable
  logs for a skipped account or an inaccessible repo), `refreshPRs` (flock on
  `prs.lock`, a request covered by a later query does not query again,
  per-account backoff after a rate limit, returns the workspaces whose PR
  changed so they are published again). Triggers: startup, created, opened
  and renamed always query; focus only when a branch is missing or older than
  the focus throttle; `--force` and `--prs` always.
- `folders.go`: `--folders <dir>...`, run by Herdr Desktop's sidebar (the user's
  dotfiles): refreshes the stale ticket and PR caches of those checkouts, with
  no workspace needed. The TUI's workspaces join the PR query and the ones that
  changed are published, or their next refresh would see no change. Each
  linked worktree then gets its descriptor (`describeFolder`), with the prompt,
  key and cache of the TUI, in `folders/<hex>.json`: `{path, branch, desc,
  ticket}`, `<hex>` being the sha256 of what `git rev-parse --show-toplevel`
  prints, without the newline. The dotfiles' `tokens.py` reads that file: the
  name and the fields are a contract. With the generation lock taken nothing is
  written and the next run tries again; an empty `desc` never replaces one of
  the same branch. No folder is published or renamed.
- `ghaccounts.go`: the org→account map (`~/.config/gh-accounts`, override
  `GH_ACCOUNTS_MAP`; spec frozen with asreviewer): `loadGHAccounts` (absent =
  silent nil map, unreadable = logged once per refresh), `accountFor`, and
  `ghAuthToken` (`gh auth token -u`, 10s timeout, injectable package var).
- `jira.go`: one ticket's parent, summary and description, cached as plain
  text in `parents/`, `summaries/`, `descriptions/` of the state dir, its
  status, status category and priority (`states/`, tab-separated, refreshed
  after `ASMETA_JIRA_STATE_TTL_SECONDS`; `jiraState`, `jiraAbbrev` for the
  code) and its browse URL (`urls/`, `jiraURL`).
- `linear.go`: Linear tickets (`linearTicket`: `LINEAR_API_KEY` set and the
  origin org in a stack with a `linear:` block, decoded here because this
  copy of `asdevconfig.go` predates `HasLinear`), `refreshLinear` (one
  aliased GraphQL query for every stale ticket, `linear/<KEY>.json`,
  `ASMETA_LINEAR_TTL_SECONDS`), `linearAbbrev` (state codes).
- `harness.go` also reads each workspace's Claude session from the same
  `herdr agent list` call (`sessionFor`: the `claude` agent with the highest
  `state_change_seq`).
- `turn.go`: why the space's Claude agent stopped (`$stop`, `$stop_kind`):
  `runHook` (`--hook`, a Claude Code hook's JSON on stdin),
  `handleDesktopHook` (the same for a Desktop terminal, only the file), `runStatus`
  (`--status`, herdr's `pane.agent_status_changed`), the mapping
  (`turnState.next`, `turnState.withStatus`), `refreshStops` (every regular
  run, before any network work).
- `pending.go`: what is left to do in a stopped space (`pending: <first> (+N)`,
  `stopped: nothing known pending`), off by default (`pendingDefault`):
  `queuePending` (the hook's side), `runPendingDrain` (`--pending-drain`,
  detached), `pendingPrompt` and `parsePending` (the model's list),
  `pendingFacts` (what the PR and ticket caches prove), `stoppedText`.
- `pendingeval.go`: `--pending-eval [sessions [skip]]`, the measure that
  decides `pendingDefault`: past sessions where the user asked what was left.
- `ai.go`: the descriptor: `planAI` (cache key and prompt), `taggedDescriptor`
  and `cleanDescriptor` (the answer), `generate` (`claude -p`, Haiku, one
  retry), the queue (`queue/`) and its lock (`ai.flock`, a kernel `flock`,
  released however the process ends).
- `lang.go`: the descriptor's language (`aiLang`): the language map
  (`~/.config/asmeta/languages`, override `ASMETA_LANG_MAP`; `loadLangMap`,
  absent = silent) by the owner of the workspace's repo (`repoOwner`).
- `session.go`: what a space with no title is about (`workIntent`): the
  heading of the checkout's `HANDOFF.md`, else the first prompt of its
  earliest Claude Code session (`projects/` of every `~/.claude*`).
- `prlabel.go`: `prDisplay`, the `$pr` label and `$pr_state` of a cached PR
  (number, state or review decision, then conflicts and checks while open).
- `coder.go`: `$coder`, the mark of the Coder bot's work (`coderBranch`,
  `coderMark`).
- `ticketkey.go`: the ticket a branch names (`branchTicket`, `projectKeys`).
  A checkout whose branch names none takes the one the aswork lineage records
  for that worktree (`checkoutTicket`, `lineageTicket` in `harness.go`; Herdr
  Desktop's `tokens.py` in the user's dotfiles mirrors the rule).
- `ticketpr.go`: a ticket's PR on another branch (`ticketBranchMatch`,
  `ticketPair`, `ticketSearches`, `searchTicketPRs`).
- `regroup.go`: the sidebar order (`regroupPlan`) and the
  `workspace.move_block` socket call.
- `ordjson.go`: JSON walked in document order, as jq's `..` does (Jira's
  document format, hook event payloads).
- Shared with the family, byte-identical (checked by `check-shared.sh`):
  `statedir.go`, `herdrbin.go`, `herdrcli.go`, `jsonfile.go`, `gitremote.go`,
  `prshare.go` (the shared PR cache; asmeta is its only writer, asgoto,
  asgotoissues and asgotopr read it),
  `asdevconfig.go` (the asdev config and Jira credentials, shared with
  asgotoissues), `scripts/release.sh`, `.github/workflows/release.yml`. Change
  them in one repo and port the change to every copy.
- There is no `ci.yml`: the family's runs a TUI check on a pty, and asmeta
  has no TUI. The release workflow vets and tests every tag.

## State

All in the state dir (`HERDR_PLUGIN_STATE_DIR`, or the same directory worked
out by `statedir.go` when run by hand): `ai/<key>` (descriptor),
`ai/<key>.fail` (cooldown marker), `parents/`, `summaries/`, `descriptions/`
(Jira, per ticket), `queue/<workspace id>`, `last/<workspace id>` (focus
throttle), `published/<workspace id>.json` (last published token set, replayed
on startup before any network work), `ticketprs/<head>_<KEY>` (last ticket PR search), `renamed/<workspace id>` (the label
asmeta gave a space it controls, given back when it stops controlling it),
`turns/<pane id>.json` and `turns/<workspace id>.lock` (the last turn state of
each pane's agent), `pending-queue/<pane id>.json`, `pending/<session id>.json`,
`pending-facts/<workspace id>.json` and `pending.flock` (the pending list),
`ai.flock`, `prs.json` and `prs.lock` (the shared PR cache), `urls/` (Jira
browse URL per ticket), `folders/<hex>.json` (a linked
worktree's descriptor, for Herdr Desktop), `linear/<KEY>.json` (a Linear ticket: title, url,
state, state type, parent, PR URLs; `found: false` for a key Linear does not
know). The layout is the bash plugin's; do not rename files
without a migration, or every descriptor is generated again.

## Behaviour that is not obvious

- The AI cache key is sha256 of `promptVersion`, the model and the basis.
  Bump `promptVersion` when the prompt changes. A language other than English
  adds `lang=` to the basis.
- The language is per workspace: the language map's row for the owner of its
  repo (the owner its PRs are opened in: the `upstream` of a fork, else the
  `origin`), else the map's `default` line, else `ASMETA_LANG`, else English.
  The map is a file because what starts asmeta may have an old
  environment: a variable changes only when that restarts. The plan
  carries the language (`aiPlan.spanish`) so the retry of a too-long answer
  speaks it too.
- The descriptor sums up titles, in this order of what exists: the PR title,
  the ticket summary (Jira's, or the Linear title) and the aswork task title
  (`taskTitleForRef`). Only with none of them: the
  `HANDOFF.md` heading or the first session prompt (`session.go`), and
  failing that the commits. PR bodies never enter the prompt or the key: a
  long body made Haiku comment on the rules instead of answering, and every
  body edit reworded the row. The ticket description is used only when there
  is no title.
- The model must answer `<descriptor>text</descriptor>`; the last tag is the
  answer and an answer without the tag is a failure, never a cached
  descriptor. An untagged or too-long answer gets one more try (the second
  told its length); then the text is cut at a word boundary.
- PR state comes normalized from `prs.json`: `draft` only while open. An
  open PR also carries `review` (approved, changes_requested,
  review_required), `checks` (success, failure, pending) and `mergeable`
  (mergeable, conflicting), each "" when GitHub says nothing; `prDisplay`
  turns them into the label. A repo with no review rule has no review word,
  so its open PRs read as a bare `pr#N`.
- Without `~/.config/gh-accounts` every query runs token-less as the active
  gh account (the pre-map behavior). The map's `default` answers for unlisted
  orgs; an org that resolves to no account also runs token-less. Tokens are
  resolved once per account per refresh, never cached across refreshes.
- The ticket comes from the branch name, else from the lineage record of the
  worktree (`checkoutTicket`). From the branch (`ticketkey.go`, `branchTicket`): an
  upper-case `KEY-123` as written, else a lower-case one (`coder/syf2-6278-...`)
  only when its project key is known, since `inbox-27` or `fix-123` have the
  same shape. Known keys: `ASMETA_TICKET_KEYS` (comma separated), every
  stack's `default_project` and the keys of the aswork task directories (a
  Linear team has no `default_project`). Who the ticket is assigned to plays
  no part.
- Branches `main`, `master`, `develop` and a detached head never look a PR up.
- A space whose branch has no PR but whose `$harness_ref` names a deliverable
  (`KEY#ID`) shows the deliverable's PR: its branch (`TASK.md` frontmatter,
  `deliverableForRef`) joins the refresh as a pair of that space
  (`deliverablePair`), and `collect` falls back to it, else to the `pr:` URL
  the task recorded when the cache still holds that pull. The case is the
  task's initial worktree, where the coordinator sits and a worker's record
  may land, while the work is on the deliverable's branch.
- Failing that, a space with a ticket shows the PR of another branch that
  names the ticket (`ticketpr.go`; case-insensitive, not followed by a
  digit). The refresh finds it with a GitHub search (`repo:<base> is:pr
  <KEY>`, kept only when the head branch names the ticket and the head repo
  is the origin), for spaces still without a PR, at most once per ticket per
  15 minutes (`ticketprs/` marks, `--force` ignores them). The match lands in
  `prs.json` as a regular branch; from then on `ticketPair` makes it a pair
  of the space and the regular query keeps it fresh, with no search. A key
  alone is weak evidence (keys get reused for unrelated work), so the PR is
  borrowed only while open, or when it was last updated after the space's
  branch started (`branchSince`, the oldest entry of the branch's reflog;
  unknown means open only). The rule holds in the search and in
  `ticketPair`, so a match the cache already holds stops being shown and
  refreshed.
- A Linear ticket's PRs (its GitHub attachments, in the space's base repo)
  come after the deliverable and before the ticket search in `resolvePR`. One
  the cache does not hold is asked by number (`pullRequest(number:)` alias,
  a pair with `number` and branch `#N`) in the regular query and lands as a
  regular branch; from then on `linearPairs` adds its branch as a pair.
- herdr takes at most 16 tokens per `report-metadata` call and a call only
  touches the tokens it names: `report` sends the set in chunks
  (`reportCalls`). Adding a token never needs dropping another.
- `$ticket` is the key alone; the state code (Linear or Jira) is its own token,
  `$ticket_state`, so the sidebar can color it by value. Readers still cut
  `$ticket` at a space (regroup does): v0.10.0 glued the code to the key.
- `$ticket_state_linear` and `$ticket_state_jira` repeat `$ticket_state_name`
  for a ticket of that tracker and are empty otherwise: herdr takes at most 16
  color rules per token, and status names are per tracker (and per Jira
  site), so the sidebar shows those two, each with its own rules.
- `$coder` marks a space with a ticket when its own branch or the head of the
  PR it shows ends in `-coder` (any case), so a local branch with no PR of its
  own that shows the Coder's PR is marked, and one with its own PR is not. The
  PR's author is not asked: it would add a field to the shared `prshare.go`
  (and its copies), every Coder PR already has the suffix, and the branch
  tells before any PR is read. `ASMETA_CODER_MARK` replaces the glyph, ""
  turns it off.
- `$pr_url` follows `$pr`: a main checkout with a merged or closed PR clears
  both. A gone space keeps `$ticket_url` and `$pr_url` with the rest, and
  clears `$session`/`$session_id`.
- The identity (`identity/<id>`) includes the Claude session id, so a
  `/clear` shows on the next focus despite the throttle.
- `$stop` has its own source (`asmeta-turn`), is never in `published/` and
  waits for no model: whatever is not certain reads as `stopped: not checked`. The
  hooks themselves are installed by the user's dotfiles, async, for Stop,
  StopFailure, UserPromptSubmit, Notification, PermissionRequest, SessionEnd,
  PreToolUse, PostToolUse and PostToolUseFailure.
- `--hook` and `--status` are flags, not subcommands: a binary that predates
  them exits 2, while a word would be taken as a workspace id and run a full
  pass. `--hook` always exits 0 and prints nothing on stdout, and ignores
  subagents (`agent_id`) and headless runs (`CLAUDE_CODE_ENTRYPOINT=sdk-*`),
  which inherit the pane of the shell they start from.
- Hook payloads carry no timestamp and async hooks arrive in any order. A
  `prompt_id` names the turn; within `turnGrace` (2s) a late event of a turn
  that is over, of the turn before or of a session that ended is ignored.
- Claude Code fires nothing when a permission is approved (until the tool
  ends), when the user interrupts a turn (no Stop at all) and for some dialogs
  (auto mode's own). herdr's status event covers those and nothing else: it
  never overrides what a Stop said. It comes once, so `runStatus` does not drop
  an early one: idle and blocked must hold for `turnGrace` from the event (the
  screen passes through idle while a dialog opens), then herdr is asked again.
  A stop taken from it is `Inferred` and any hook overrides it. Idle closes a
  dialog only when herdr had seen it blocked (`Seen`): herdr knows dialogs by
  their text and may miss one. A background task that wakes the agent is a
  plain UserPromptSubmit.
- `HERDR_PANE_ID=hc:<terminal>` is a Herdr Desktop terminal. It writes
  `turns/desktop-<terminal>:p1.json` in `~/.local/state/herdr-desktop` (unless
  `HERDR_PLUGIN_STATE_DIR` says otherwise) and never runs herdr. The dotfiles'
  `turns.js` reads that file: the name, `kind`, `text`, `at` and `dialog` are a
  contract. The id `desktop-<terminal>:p1`, which the dotfiles' `desktop-turn.sh`
  makes up, is the same pane.
- The `turns/` lock is never held across a herdr call. Reports are ordered by
  `--seq`, taken before the files are read; a failed one leaves
  `turns/<workspace id>.unpublished` and the next event reports again. On
  startup the same mark (`0`) stays until no pane of the space is hidden.
- The pending list is off: `--pending-eval` gave 44% of first-item hits on
  2026-12-24 and the bar is 80% with no false "nothing pending".
  `~/.config/asmeta/pending` (`on` or `off`; `ASMETA_PENDING_FILE` points
  elsewhere) overrides `pendingDefault`. Changing the prompt means running the
  evaluation again, and tuning only on sessions outside its sample (`skip`).
- A list counts only for the stop it was made for (`pendingList.At` is the
  `turnState.At` of that stop); without one, or when the model gave no
  `<pending>` tag, `$stop` stays `stopped: not checked`. Among stopped panes of a
  space, one with something left wins, and one nobody knows about beats "no
  known pending items" (`stopRank`).
- The list is worded at every publish from `pending/` and `pending-facts/`, so
  a PR that merges or fails later rewords it with no model call. An open PR is
  always something left.
- A transcript is read only by the account it belongs to: the drain runs the
  model with the session's `CLAUDE_CONFIG_DIR`, passes on no credential of its
  own environment (`accountEnv`) and refuses a transcript outside that
  directory (`ownTranscript`). It asks GitHub for every workspace, not one,
  because `LastQueryStartedAt` makes waiting refreshes count on that, and the
  spaces whose PR changed get a regular run of their own (`startPass`), which
  also makes descriptors and regroups.
- `turnState.Said` (a hash of the last message) tells apart two stops of one
  turn, when a Stop hook makes the agent go on; it is only set while the list
  is on. `pendingFacts.Known` needs an answer about the space's own PR less
  than an hour old (`pendingFresh`), and the drain one newer than itself: with
  `gh` failing no list shows, since an unknown open PR would read as nothing
  left. Another PR of the ticket last seen open longer ago (`Unsure`) only
  forbids the empty list.
- An item goes only when every PR it names is merged or closed
  (`pendingFacts.settled`); one of another repo cannot be told and stays. An
  item saying the work can be merged or closed never reaches the row
  (`reClearance`), and a list of nothing else is no answer.
- `HERDR_PANE_ID` keeps the id a pane started with; after a move to another
  workspace `pane get` answers it with the new one (`followPane`), kept in
  `turns/<old pane id>.moved` so the next hooks need not ask.
- Focus events are throttled per workspace (`last/`); focus and rename never
  regroup.
- A linked worktree whose checkout is gone (`os.IsNotExist` on the stat of
  herdr's `checkout_path`) keeps its row: `gone.go` republishes the last
  `published/<id>.json` plus `$gone=deleted`, with fresh harness IDs winning
  when the lineage still names the space. Missing `ticket`/`pr`/`pr_state`
  are recovered from local files only, one field at a time, never replacing a
  kept value: the aswork task (`TASK.md` frontmatter only) whose deliverable
  `repo` is the same path as herdr's `repo_root` and whose branch, with `/` as
  `-`, is the checkout's directory name; else the one `prs.json` branch with
  that directory name, whose PR is historical and not refreshed (a gone space
  makes no pair, and the cache drops branches unchecked for 30 days). More
  than one match recovers nothing. Any other stat failure keeps the last set
  without `$gone`. Such a space still counts as controlled (label kept) and
  still takes part in regroup with its recovered tokens.

## Build & run

```bash
go build -o asmeta .
go vet ./... && go test ./...
./asmeta --all                   # every workspace of the running server
HERDR_PLUGIN_STATE_DIR=/tmp/s/asumaran.asmeta ./asmeta <id>   # scratch state dir (prs.json is a sibling of the state dir)
```

Install: a release asset, `go install github.com/asumaran/asmeta@latest` or, in a
checkout, `scripts/fetch-binary.sh` (README). The user's `~/.local/bin/asmeta`
links to the binary of the main checkout.

## Commits & releases

Conventional Commits; never mention AI tooling. Default branch `main`.
`scripts/release.sh <X.Y.Z>` cuts a release (only when asked).
