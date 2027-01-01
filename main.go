// asmeta reports what each workspace is about as herdr Space sidebar tokens.
//
//	asmeta                 workspace from the herdr hook env (event / action)
//	asmeta <workspace_id>  one workspace
//	asmeta --all           every workspace
//	--force                ignore the focus throttle
//	--regen                drop the cached AI descriptor and generate it again
//	--prs                  refresh the shared PR cache now and publish what changed
//	--folders <dir>...     bring the ticket and PR caches of these checkouts up to date
//	                       and keep a descriptor file per linked worktree, whether or
//	                       not a workspace is open on them (folders.go)
//	--hook                 a Claude Code hook: its JSON on stdin (turn.go)
//	--status               herdr's pane.agent_status_changed event (turn.go)
//	--pending-drain        answer the queued stops (pending.go); the hook starts it
//	--pending-eval [n [skip]]  measure the pending list on past sessions (pendingeval.go)
//
// Tokens: $gone ("deleted" on a space whose linked worktree was removed; the
// rest of its row is kept, gone.go), $title (row 1: the descriptor on a linked worktree, the task
// title on an aswork coordinator space (taskdir.go), the workspace
// label elsewhere), $desc (the descriptor alone, what asgoto searches),
// $ticket, $parent, $pr ("pr#123 draft", "pr#123 approved, ci failed":
// the number, the state and what stands in the way, prlabel.go; kept for
// sorting; a main checkout only shows it while the PR is open or draft),
// $pr_state (draft, merged, closed, approved, changes requested or in
// review), $ticket_state and $ticket_state_name (the short code and the full
// name of the ticket's state in Linear or Jira: "prog", "In Progress"), $ticket_state_linear / $ticket_state_jira (that name again, set only for a ticket of that tracker), $ticket_priority (its Linear or Jira priority, "High"; empty for none), $ticket_url (the Linear issue or Jira
// browse URL), $pr_url (the URL of the PR $pr names), $session / $session_id
// (the first 8 characters and the whole Claude session id of the space's
// claude agent, harness.go), $ref (a coordinator space's deliverables summary; a git
// branch is herdr's own `branch` token, which follows the pane's cwd on its
// own and so never goes stale), and $harness /
// $harness_ref (the aswork worker name and task ref of the lineage record
// naming this workspace, empty outside the harness).
// $pr_num, $pr_status and $pr_checks are $pr in parts ("pr#12", "draft",
// "conflicts, ci failed"; prlabel.go), so the sidebar can color each.
// $coder is a robot glyph on a space with a ticket whose branch, or the PR it
// shows, is the Coder bot's (coder.go); empty elsewhere.
// $stop and $stop_kind say why the space's Claude agent stopped, or that it is
// working; they have their own entries, source and state (turn.go).
// $sep is a dotted rule ("· · ·") on linked worktrees only, for a closing row.
//
// The spaces whose title asmeta owns (a linked worktree, an aswork task
// space) also get it as their herdr label (workspace rename), so the
// sidebar's native workspace token shows it. Every other space keeps herdr's
// automatic label, which follows the pane's cwd on its own. A label asmeta
// set is remembered (renamed/<workspace id>) and given back when the space
// stops being one of those: herdr never takes a renamed label back on its
// own, so a space created from a linked worktree's pane and then moved to
// another checkout would keep that worktree's title for good.
//
// Sources: branch name (ticket key), the shared PR cache (prs.json, which this
// plugin writes with one GitHub query for every workspace: prfetch.go,
// prshare.go), Jira REST (parent,
// summary, description; stacks from ~/.claude/asdev.local.md, the same file
// asdev / asgotoissues read), Linear GraphQL for the tickets of a stack with
// a `linear:` block (title, state, parent, linked PRs; linear.go) and
// `claude -p` (Haiku) for the descriptor.
//
// The descriptor is stable: it sums up the titles of the PR, the ticket and
// the aswork task, and changes only when one of them does. A space with no
// title is summed up from its HANDOFF.md heading or the first prompt of its
// first Claude Code session (session.go), else from its commits. Until it
// exists, or when generation fails, it falls back to the PR title, the Jira
// summary, the task title, then the label. Every hook publishes the fallback first; AI
// generation goes through a queue drained by a single process at a time, so
// concurrent events never pile up model calls or herdr plugin command slots.
//
// Every published token set is kept in published/<workspace id>.json. The
// startup hook replays those files before any network work, so the sidebar
// fills at once after a server restart (herdr does not persist tokens) and
// the refresh then corrects whatever changed while the server was down.
// A created workspace likewise publishes a provisional set (label, branch,
// harness) before any network work. Focus events are throttled, except when
// the pane moved to another checkout or branch since the last publish
// (identity/<id>): herdr emits no event for a cd or a git checkout, so the
// next focus must correct the tokens.
//
// After reporting, the linked worktrees of each repo are reordered in the
// sidebar (regroup.go). ASMETA_REGROUP=0 disables it. Focus and rename events
// never reorder.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// version is stamped at build time with -ldflags "-X main.version=<tag>".
var version = "dev"

const source = "asumaran.asmeta"

var (
	stateDir      string
	focusThrottle int64
	jiraTTL       int64
	claudeBin     string
)

var ticketRe = regexp.MustCompile(`[A-Z][A-Z0-9]+-[0-9]+`)

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "asmeta: "+format+"\n", args...)
}

func envInt(name string, def int64) int64 {
	if v, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return v
	}
	return def
}

// ---- small file helpers (the state is plain-text files, one per fact) ----

// fileAge is the whole seconds since path was last modified.
func fileAge(path string) (int64, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return time.Now().Unix() - fi.ModTime().Unix(), true
}

// writeText writes s and a newline to path, atomically.
func writeText(path, s string) { writeFileAtomic(path, []byte(s+"\n")) }

// readText is the file without its trailing newlines (what $(cat f) gave).
func readText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return chomp(string(data))
}

// chomp drops every trailing newline, as a shell command substitution does.
func chomp(s string) string { return strings.TrimRight(s, "\n") }

// cutRunes keeps the first n characters of s.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

// gitOut runs git in dir and returns its stdout without trailing newlines,
// "" on failure.
func gitOut(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return chomp(string(out))
}

// ---- herdr ----

type wsEntry struct {
	ID       string            `json:"workspace_id"`
	Label    string            `json:"label"`
	Tokens   map[string]string `json:"tokens"`
	Worktree *wsWorktree       `json:"worktree"`
}

// wsWorktree is the worktree block herdr keeps for a space, even after the
// checkout directory is deleted.
type wsWorktree struct {
	CheckoutPath string `json:"checkout_path"`
	IsLinked     bool   `json:"is_linked_worktree"`
	RepoKey      string `json:"repo_key"`
	RepoRoot     string `json:"repo_root"`
}

type paneCache struct {
	loaded bool
	byWS   map[string]string
}

type wsList struct {
	Result struct {
		Workspaces []wsEntry `json:"workspaces"`
	} `json:"result"`
	panes *paneCache
}

func workspaceList() (wsList, error) {
	l := wsList{panes: &paneCache{}}
	out, err := herdrRun("workspace", "list")
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(out, &l)
}

// loadPaneCwds fetches the first non-empty cwd per workspace in one `herdr
// pane list` call.
func loadPaneCwds() map[string]string {
	out, err := herdrRun("pane", "list")
	if err != nil {
		return nil
	}
	var l struct {
		Result struct {
			Panes []struct {
				WorkspaceID string `json:"workspace_id"`
				Cwd         string `json:"cwd"`
			} `json:"panes"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &l) != nil {
		return nil
	}
	byWS := map[string]string{}
	for _, p := range l.Result.Panes {
		if p.Cwd != "" {
			if _, ok := byWS[p.WorkspaceID]; !ok {
				byWS[p.WorkspaceID] = p.Cwd
			}
		}
	}
	return byWS
}

// firstPaneCwd is the cwd of the first pane of a workspace, memoized per
// workspaceList when list carries a paneCache.
func firstPaneCwd(list wsList, id string) string {
	if list.panes != nil {
		if !list.panes.loaded {
			list.panes.byWS = loadPaneCwds()
			list.panes.loaded = true
		}
		return list.panes.byWS[id]
	}
	return loadPaneCwds()[id]
}

// ---- what a workspace is ----

type workspace struct {
	id, label, path string
	cwd             string
	linked          bool
	branch, ticket  string
	parent          string
	prNum, prLabel  string
	prState         string
	prTitle         string
	prBase          string
	prURL           string
	prHead          string // the PR's head branch, which may be another than the space's
	jiraSummary     string // the ticket's title, from Jira or Linear
	jiraDesc        string
	ticketState     string // the short code of the ticket's state (linearAbbrev, jiraAbbrev)
	ticketStateName string // that state as Linear or Jira names it ("In Progress")
	ticketPriority  string // its priority as Linear or Jira labels it ("High"); "" for none
	ticketTracker   string // where the ticket lives: "linear" or "jira"
	ticketURL       string
	sessionID       string // the Claude session of the space's claude agent
	linearIssue     *linearIssue
	linearRead      bool   // linearIssue was looked up (linearOf)
	taskTitle       string // the aswork task's title, by the harness ref
	harness         string
	harnessRef      string
	// gone: herdr still names a linked worktree whose checkout was deleted
	// (gone.go); gonePath is that checkout, repoRoot its repo's main one.
	// keep: the checkout could not be statted for another reason (a transient
	// failure): the last published set is kept, without the gone marker.
	gone, keep         bool
	gonePath, repoRoot string
}

// collect works out one workspace of a `workspace list`: its checkout and
// branch (locate), its PR from the shared cache, its ticket from Jira.
func collect(list wsList, id string) *workspace {
	return collectWithPRs(list, id, loadSharedPRs())
}

// collectWithPRs is collect using an already-loaded shared PR cache.
func collectWithPRs(list wsList, id string, prs sharedPRs) *workspace {
	w := locateWithSession(list, id)
	resolveWork(w, prs)
	return w
}

// resolveWork fills what a located checkout is about: its harness IDs and
// task, its PR from the shared cache, its ticket from Linear or Jira.
func resolveWork(w *workspace, prs sharedPRs) {
	w.harness, w.harnessRef = harnessFor(w.id, orDefault(w.path, w.cwd))
	if w.path == "" {
		return
	}
	w.taskTitle = taskTitleForRef(w.harnessRef)
	resolvePR(w, prs)
	switch {
	case w.ticket == "":
	case linearTicket(w):
		w.ticketTracker = "linear"
		// A Linear ticket never goes to Jira; until its first fetch it has
		// no title, state nor URL.
		if li := linearOf(w); li != nil {
			w.jiraSummary = li.Title
			w.parent = li.Parent
			w.ticketState = linearAbbrev(li.State, li.StateType)
			w.ticketStateName = li.State
			w.ticketPriority = li.Priority
			w.ticketURL = li.URL
		}
	default:
		w.ticketTracker = "jira"
		parent, kind, summary, desc := jiraLoad(w.ticket)
		// An epic is a container, not a sibling group: only real parents are shown.
		if kind != "Epic" {
			w.parent = parent
		}
		w.jiraSummary = summary
		w.jiraDesc = desc
		w.ticketState, w.ticketStateName, w.ticketPriority = jiraState(w.ticket)
		w.ticketURL = jiraURL(w.ticket)
	}
}

// locate finds a workspace's checkout, branch and ticket. Everything runs
// against the checkout with git -C: hooks start in the plugin's directory.
func locate(list wsList, id string) *workspace {
	w := &workspace{id: id}
	var row *wsEntry
	for i := range list.Result.Workspaces {
		if list.Result.Workspaces[i].ID == id {
			row = &list.Result.Workspaces[i]
			break
		}
	}
	if row == nil {
		return w
	}
	w.label = row.Label
	if row.Worktree != nil {
		w.path, w.linked = row.Worktree.CheckoutPath, row.Worktree.IsLinked
		w.repoRoot = row.Worktree.RepoRoot
	}
	if w.path == "" {
		// herdr reported no worktree metadata (the space predates its git
		// discovery): the first pane's cwd still tells which checkout it is.
		// The cwd is kept even outside git: a coordinator space sits in
		// ~/.claude/work/<KEY>, which is what its lineage record points at.
		if cwd := firstPaneCwd(list, id); cwd != "" {
			w.cwd = cwd
			if top := gitOut(cwd, "rev-parse", "--show-toplevel"); top != "" {
				w.path = top
				w.linked = linkedCheckout(top)
			}
		}
	}
	if fi, err := os.Stat(w.path); w.path == "" || err != nil || !fi.IsDir() {
		if w.path != "" && w.linked && err != nil {
			if os.IsNotExist(err) {
				w.gone, w.gonePath = true, w.path
			} else {
				w.keep, w.gonePath = true, w.path
			}
		}
		w.path = ""
		return w
	}

	w.branch = gitOut(w.path, "branch", "--show-current")
	w.ticket = checkoutTicket(w.path, w.branch)
	return w
}

// locateWithSession is locate plus the space's Claude session, which the
// identity holds.
func locateWithSession(list wsList, id string) *workspace {
	w := locate(list, id)
	w.sessionID = sessionFor(id)
	return w
}

// linkedCheckout says whether top is a linked worktree: its git dir is not
// the repo's common one.
func linkedCheckout(top string) bool {
	gitDir := gitOut(top, "rev-parse", "--absolute-git-dir")
	return gitDir != "" && gitDir != commonDir(top)
}

// commonDir is the physical path of the checkout's common git dir.
func commonDir(top string) string {
	d := gitOut(top, "rev-parse", "--git-common-dir")
	if d == "" {
		return ""
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(top, d)
	}
	if real, err := filepath.EvalSymlinks(d); err == nil {
		return real
	}
	return ""
}

// resolvePR fills w's PR fields from the shared cache: its own branch's PR;
// else the PR of the deliverable its harness ref names (prfetch.go,
// deliverablePair), by its branch, else by the URL the task recorded when
// the cache still holds it; else the PR Linear links to its ticket, in the
// space's repo (linearPRURL); else the PR of another branch that names its
// ticket (ticketpr.go). w needs its harness ref.
func resolvePR(w *workspace, prs sharedPRs) {
	if pair, ok := pairOf(w); ok {
		readPR(w, prs, pair)
	}
	if w.prNum != "" {
		return
	}
	if pair, ok := deliverablePair(w); ok {
		readPR(w, prs, pair)
	}
	if w.prNum == "" && w.harnessRef != "" {
		if d := deliverableForRef(w.harnessRef); d != nil && d.pr != "" {
			if pr, ok := prs.pull(d.pr); ok {
				applyPR(w, pr, d.pr)
			}
		}
	}
	if w.prNum == "" {
		if url := linearPRURL(w, prs); url != "" {
			if pr, ok := prs.pull(url); ok {
				applyPR(w, pr, url)
			}
		}
	}
	if w.prNum == "" {
		if pair, ok := ticketPair(w, prs); ok {
			readPR(w, prs, pair)
		}
	}
}

// readPR fills the PR fields from the shared cache (prfetch.go writes it).
func readPR(w *workspace, prs sharedPRs, pair prPair) {
	pr, _, _ := prs.branch(pair.head, pair.branch)
	if pr == nil {
		return
	}
	url := ""
	if b, ok := prs.Branches[strings.ToLower(pair.head)][pair.branch]; ok && b.URL != nil {
		url = *b.URL
	}
	applyPR(w, *pr, url)
}

// applyPR fills the PR fields of w from one cached PR, found at url.
func applyPR(w *workspace, pr sharedPR, url string) {
	w.prURL = url
	w.prNum = strconv.Itoa(pr.Number)
	w.prLabel, w.prState = prDisplay(pr)
	w.prBase = chomp(pr.Base)
	w.prHead = pr.Head
	w.prTitle = chomp(pr.Title)
}

// branchCommits are the subjects of the commits the branch adds over its base
// (the PR's, else the remote default branch); "" when the base cannot be
// resolved.
func branchCommits(w *workspace) string {
	base := "origin/HEAD"
	if w.prBase != "" {
		base = "origin/" + w.prBase
	}
	if exec.Command("git", "-C", w.path, "rev-parse", "--verify", "-q", base).Run() != nil {
		return ""
	}
	return gitOut(w.path, "log", "-20", "--format=%s", base+"..HEAD")
}

var (
	reCCPrefix   = regexp.MustCompile(`^[a-z]+(\([^)]*\))?!?:[[:space:]]*`)
	reTicketLead = regexp.MustCompile(`^\[?` + ticketRe.String() + `\]?[,:]?[[:space:]]*`)
)

// describe strips what the other tokens already say from a title: the
// Conventional Commits prefix ("fix(eshop|seo): ") and a leading ticket key
// ("ESHOP-2562 ", "ESHOP-2567, "). Line by line, as sed does.
func describe(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = reCCPrefix.ReplaceAllString(l, "")
		lines[i] = reTicketLead.ReplaceAllString(l, "")
	}
	return chomp(strings.Join(lines, "\n"))
}

// ---- publishing ----

// tokenNames is the order tokens are reported in. A token whose value is ""
// is cleared; title is always set.
var tokenNames = []string{"title", "desc", "ticket", "ticket_state", "ticket_state_name", "ticket_priority", "ticket_url", "parent", "pr", "pr_state", "pr_url", "ref", "harness", "harness_ref", "session", "session_id", "gone", "sep", "pr_num", "pr_status", "pr_checks", "ticket_state_linear", "ticket_state_jira", "coder"}

// tokensFor is the token set a workspace publishes, with the cached
// descriptor of p. A missing name reads as "".
func tokensFor(w *workspace, p aiPlan) map[string]string {
	return withPRParts(tokensBase(w, p))
}

// tokensBase is tokensFor before the $pr label is split into its parts.
func tokensBase(w *workspace, p aiPlan) map[string]string {
	if w.gone || w.keep {
		return goneTokens(w)
	}
	if w.path == "" {
		// No checkout: a coordinator space (the pane sits in an aswork task
		// dir) renders the task; anything else keeps its name, plus the
		// harness IDs when a lineage record points at the cwd.
		var tokens map[string]string
		if t := taskInfoFor(w.cwd); t != nil {
			tokens = taskTokens(w, t)
		} else {
			tokens = map[string]string{
				"title": w.label, "harness": w.harness, "harness_ref": w.harnessRef,
			}
		}
		tokens["session"], tokens["session_id"] = shortSession(w.sessionID), w.sessionID
		return tokens
	}
	var title, desc string
	if w.linked {
		cached := ""
		if p.key != "" && aiCached(p.key) {
			cached = readText(aiCache(p.key))
		}
		for _, c := range []string{cached, describe(w.prTitle), describe(w.jiraSummary), w.taskTitle} {
			if strings.ReplaceAll(c, " ", "") != "" {
				desc = c
				break
			}
		}
		title = orDefault(desc, w.label)
	} else {
		title = w.label
	}
	parent := ""
	if w.parent != "" {
		parent = "↳ " + w.parent
	}
	ticket := w.ticket
	if ticket == "" {
		// A harness worker on a GitHub-issue task: the branch carries no
		// Jira KEY, so inherit the Issue#n its task shows (taskdir.go).
		ticket = issueTicketForRef(w.harnessRef)
	}
	pr, prState, prURL := w.prLabel, w.prState, w.prURL
	if !w.linked && (prState == "merged" || prState == "closed") {
		// The main checkout parked on a branch whose PR is already merged or
		// closed: that PR is history, not what the space is about. The row
		// reads as herdr renders it on its own (branch, git status). A linked
		// worktree keeps it: the worktree exists for that PR, and "merged"
		// marks it ready to clean up.
		pr, prState, prURL = "", "", ""
	}
	ticketState, ticketStateName, ticketPriority := "", "", ""
	if ticket != "" {
		ticketState, ticketStateName, ticketPriority = w.ticketState, w.ticketStateName, w.ticketPriority
	}
	// The state name once more under its tracker's own token, so the sidebar
	// can give each tracker its own color rules (herdr caps them per token).
	stateLinear, stateJira := "", ""
	switch w.ticketTracker {
	case "linear":
		stateLinear = ticketStateName
	case "jira":
		stateJira = ticketStateName
	}
	// The mark goes with the ticket. Either signal is enough: the space's own
	// branch, or the PR shown, which may be the Coder's on a local branch.
	coder := ""
	if ticket != "" && (coderBranch(w.branch) || pr != "" && coderBranch(w.prHead)) {
		coder = coderMark()
	}
	sep := ""
	if w.linked {
		sep = separator()
	}
	return map[string]string{
		"sep":   sep,
		"title": title, "desc": desc, "ticket": ticket, "ticket_state": ticketState, "ticket_state_name": ticketStateName, "ticket_priority": ticketPriority,
		"ticket_state_linear": stateLinear, "ticket_state_jira": stateJira,
		"ticket_url": w.ticketURL, "parent": parent, "coder": coder,
		"pr": pr, "pr_state": prState, "pr_url": prURL,
		"harness": w.harness, "harness_ref": w.harnessRef,
		"session": shortSession(w.sessionID), "session_id": w.sessionID,
	}
}

// separator is the $sep token of a linked worktree: a rule the sidebar can
// put as a space's last row, so worktrees read apart from each other.
// ASMETA_SEPARATOR replaces it (a blank that herdr still renders, say
// U+2800, gives an empty row; "" turns it off).
func separator() string {
	if v, ok := os.LookupEnv("ASMETA_SEPARATOR"); ok {
		return v
	}
	return strings.TrimSpace(strings.Repeat("· ", 20))
}

// reportMax is how many tokens herdr takes in one report-metadata call.
const reportMax = 16

// reportArgs is the report-metadata command for the tokens named.
func reportArgs(id string, tokens map[string]string, names []string) []string {
	args := []string{"workspace", "report-metadata", id, "--source", source}
	for _, name := range names {
		if v := tokens[name]; v != "" || name == "title" {
			args = append(args, "--token", name+"="+v)
		} else {
			args = append(args, "--clear-token", name)
		}
	}
	return args
}

// reportCalls are the report-metadata commands that publish a whole token
// set: herdr refuses a report of more than reportMax tokens, and a report
// only touches the tokens it names, so the set goes in as many calls as it
// needs.
func reportCalls(id string, tokens map[string]string) [][]string {
	var calls [][]string
	for i := 0; i < len(tokenNames); i += reportMax {
		calls = append(calls, reportArgs(id, tokens, tokenNames[i:min(i+reportMax, len(tokenNames))]))
	}
	return calls
}

// report publishes a token set, stopping at the first call herdr refuses.
func report(id string, tokens map[string]string) error {
	for _, args := range reportCalls(id, tokens) {
		if err := herdrDo(args...); err != nil {
			return err
		}
	}
	return nil
}

// publishedCache is where a workspace's last published token set lives.
func publishedCache(id string) string {
	return filepath.Join(stateDir, "published", id+".json")
}

// identityFile is where the checkout (or cwd) and branch the last published
// tokens were computed from live. The focus throttle is skipped when it no
// longer matches: a space whose pane moved to another checkout, or whose
// checkout switched branch, must not keep the old tokens for two minutes.
func identityFile(id string) string {
	return filepath.Join(stateDir, "identity", id)
}

// identityOf is what identityFile records for a workspace. The Claude
// session is part of it, so a /clear (a new session) is shown on the next
// focus without waiting for the throttle.
func identityOf(w *workspace) string {
	id := orDefault(w.path, w.cwd) + "\n" + w.branch
	if w.sessionID != "" {
		id += "\n" + w.sessionID
	}
	return chomp(id)
}

// controlled says whether asmeta owns a space's title, and so its label: a
// linked worktree, or an aswork task space.
func controlled(w *workspace) bool {
	return w.linked || (w.path == "" && taskInfoFor(w.cwd) != nil)
}

// renamedFile is where the label asmeta gave a workspace lives while it owns
// it. It tells a label asmeta set from one the user typed, when the space
// stops being asmeta's (releaseLabel).
func renamedFile(id string) string {
	return filepath.Join(stateDir, "renamed", id)
}

// maybeRename carries a controlled space's title into herdr's own label. The
// sidebar's first row is the native workspace token, which herdr keeps in
// sync with the pane's cwd on its own; asmeta only overrides it on the spaces
// whose title it owns (a linked worktree, an aswork task space) and never
// touches the rest. A label that already matches is left alone: renaming it
// again would cycle through the workspace.renamed hook. The label it set is
// remembered, so releaseLabel can give it back later. A label typed by hand
// after asmeta set one (it no longer matches the remembered one) is the
// user's and stays, even while asmeta owns the space.
func maybeRename(w *workspace, title string) {
	if !controlled(w) || title == "" {
		return
	}
	if own := readText(renamedFile(w.id)); own != "" && w.label != own {
		return
	}
	if title != w.label {
		if err := herdrDo("workspace", "rename", w.id, title); err != nil {
			logf("rename failed for %s: %v", w.id, err)
			return
		}
		w.label = title
	}
	writeText(renamedFile(w.id), title)
}

// releaseLabel gives a space asmeta no longer controls its own label back.
// A workspace created from a linked worktree's pane is that worktree's
// (herdr starts it in the pane's cwd) and gets its title as a label; when
// the pane then moves to another checkout (herdr emits no event for a cd,
// the next focus catches it through identity/<id>) the space is no longer
// asmeta's, and herdr does not take a renamed label back on its own: without
// this it would keep the other worktree's title for good. Only the label
// asmeta set goes back (a label typed by hand since is the user's), to
// herdr's own, the folder of the checkout the pane sits in. It runs before
// the tokens are built, so the title token says the same.
func releaseLabel(w *workspace) {
	if controlled(w) {
		return
	}
	own := readText(renamedFile(w.id))
	if own == "" {
		return
	}
	natural := filepath.Base(orDefault(w.path, w.cwd))
	if w.label == own && natural != "." && natural != "/" && natural != w.label {
		if err := herdrDo("workspace", "rename", w.id, natural); err != nil {
			logf("rename failed for %s: %v", w.id, err)
			return
		}
		w.label = natural
	}
	os.Remove(renamedFile(w.id))
}

// publish reports the workspace's tokens, with the cached descriptor of p,
// and keeps what it said on disk so the next server start replays it at once
// (herdr does not persist tokens across a restart).
func publish(w *workspace, p aiPlan) {
	releaseLabel(w)
	tokens := tokensFor(w, p)
	if err := report(w.id, tokens); err != nil {
		logf("report-metadata failed for %s: %v", w.id, err)
		return
	}
	maybeRename(w, tokens["title"])
	writeJSONFile(publishedCache(w.id), tokens)
	writeText(identityFile(w.id), identityOf(w))
	if w.path == "" {
		return
	}
	writeFileAtomic(filepath.Join(stateDir, "last", w.id), nil)
	logf("%s %s title=%s ticket=%s parent=%s pr=%s", w.id, orDefault(w.branch, "?"), tokens["title"], w.ticket, w.parent, w.prLabel)
}

// replayPublished reports each workspace's last published token set again,
// straight from disk, so the sidebar fills at once after a server restart
// while the slow refresh below (GitHub, Jira, git) recomputes everything.
// Stale-while-revalidate, as the rest of the family renders.
func replayPublished(list wsList) {
	n := 0
	for _, row := range list.Result.Workspaces {
		var tokens map[string]string
		readJSONFile(publishedCache(row.ID), &tokens)
		if len(tokens) == 0 {
			continue
		}
		if err := report(row.ID, tokens); err != nil {
			logf("replay failed for %s: %v", row.ID, err)
			continue
		}
		n++
	}
	if n > 0 {
		logf("replayed %d workspaces from the published cache", n)
	}
}

// ---- entry ----

// workspaceFromEnv is the workspace a hook or an action is about.
func workspaceFromEnv() string {
	if id := os.Getenv("HERDR_WORKSPACE_ID"); id != "" {
		return id
	}
	for _, name := range []string{"HERDR_PLUGIN_EVENT_JSON", "HERDR_PLUGIN_CONTEXT_JSON"} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		if ids := parseOrdered([]byte(v)).stringsUnder("workspace_id"); len(ids) > 0 {
			return ids[0]
		}
		return ""
	}
	return ""
}

// loadSecrets reads ~/.secrets into the environment: hooks inherit the
// server's environment, which may predate edits to it. The file is shell, so
// a shell reads it.
func loadSecrets() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	path := filepath.Join(home, ".secrets")
	if _, err := os.Stat(path); err != nil {
		return
	}
	out, err := exec.Command("bash", "-c", `set -a; source "$1" >/dev/null 2>&1; env -0`, "bash", path).Output()
	if err != nil {
		return
	}
	for _, kv := range strings.Split(string(out), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" && os.Getenv(k) != v {
			os.Setenv(k, v)
		}
	}
}

// loadSettings sets what a run that may reach the network needs.
func loadSettings() {
	stateDir = stateDirFor("asmeta")
	focusThrottle = envInt("ASMETA_FOCUS_THROTTLE_SECONDS", 120)
	jiraTTL = envInt("ASMETA_SUMMARY_TTL_SECONDS", 21600)
	linearTTL = envInt("ASMETA_LINEAR_TTL_SECONDS", 600)
	jiraStateTTL = envInt("ASMETA_JIRA_STATE_TTL_SECONDS", 600)
	claudeBin = findClaude()
}

// findClaude is the claude binary the model calls run.
func findClaude() string {
	if bin := os.Getenv("ASMETA_CLAUDE_BIN"); bin != "" {
		return bin
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "bin", "claude")
	}
	return ""
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	// The turn entries run on every Claude turn: no secrets, no network, none
	// of the setup below. They are flags so that a binary that predates them
	// refuses them instead of taking the word as a workspace id.
	if len(argv) == 1 && (argv[0] == "--hook" || argv[0] == "--status") {
		stateDir = stateDirFor("asmeta")
		if argv[0] == "--hook" {
			return runHook(os.Stdin)
		}
		return runStatus()
	}
	if len(argv) == 1 && argv[0] == "--pending-drain" {
		loadSettings()
		return runPendingDrain()
	}
	if len(argv) > 0 && argv[0] == "--pending-eval" {
		claudeBin = findClaude()
		return runPendingEval(argv[1:], os.Stdout)
	}
	if len(argv) > 0 && argv[0] == "--folders" {
		loadSettings()
		os.MkdirAll(stateDir, 0o755)
		loadSecrets()
		defer releaseLock()
		return runFolders(argv[1:])
	}
	all, force, regen, prsOnly := false, false, false, false
	var ids []string
	for _, arg := range argv {
		switch {
		case arg == "--all":
			all = true
		case arg == "--force":
			force = true
		case arg == "--regen":
			regen = true
		case arg == "--prs":
			prsOnly = true
		case arg == "-version" || arg == "--version":
			fmt.Println(version)
			return 0
		case strings.HasPrefix(arg, "-"):
			logf("unknown flag %s", arg)
			return 2
		default:
			ids = append(ids, arg)
		}
	}
	event := os.Getenv("HERDR_PLUGIN_EVENT")
	if event == "startup" {
		all = true
	}
	loadSettings()
	os.MkdirAll(stateDir, 0o755)
	loadSecrets()
	defer releaseLock()

	list, err := workspaceList()
	if err != nil {
		logf("herdr workspace list failed")
		return 1
	}
	// On startup every token map is empty (herdr does not persist them), and
	// the refresh below takes seconds: replay the last published set first.
	if event == "startup" {
		replayPublished(list)
	}
	// $stop next, for the same reason and with no network either; before the
	// focus throttle, so a killed agent stops showing on the next focus.
	if !prsOnly {
		refreshStops(list, stopTargets(list, ids, all), event == "startup")
	}
	// A new space renders at once: before the PR/Jira work below, report a
	// cheap provisional set (the herdr label, the branch, the harness IDs).
	// The full pass in this same run then corrects it.
	if event == "workspace.created" || event == "worktree.opened" {
		if id := workspaceFromEnv(); id != "" {
			w := locateWithSession(list, id)
			w.harness, w.harnessRef = harnessFor(w.id, orDefault(w.path, w.cwd))
			publish(w, aiPlan{})
		}
	}
	// The PR cache first: one query for every workspace, and every workspace
	// whose PR changed is published again, not only the one this run is for.
	mode := refreshAlways
	switch {
	case force || prsOnly:
		mode = refreshForced
	case event == "workspace.focused":
		mode = refreshIfStale
	}
	// Linear first: the PRs it links to a ticket join the PR refresh.
	located := locateAll(list)
	changed := refreshLinear(located, force)
	changed = append(changed, refreshPRsFor(located, mode)...)

	switch {
	case prsOnly:
	case all:
		for _, w := range list.Result.Workspaces {
			ids = append(ids, w.ID)
		}
	case len(ids) == 0:
		id := workspaceFromEnv()
		if id == "" {
			logf("no workspace id (pass one or run from a herdr hook)")
			return 2
		}
		ids = []string{id}
		if event == "workspace.focused" && !force {
			if age, ok := fileAge(filepath.Join(stateDir, "last", id)); ok && age < focusThrottle {
				// The throttle protects gh and Jira, not a moved space: when
				// the pane now sits in another checkout, or the checkout on
				// another branch, than the published tokens came from,
				// refresh on this focus anyway.
				w := locateWithSession(list, id)
				if identityOf(w) == readText(identityFile(id)) {
					ids = nil
				}
			}
		}
	}
	ids = uniq(append(ids, changed...))
	if len(ids) == 0 {
		return 0
	}

	publishAll(list, ids, regen)
	switch event {
	case "workspace.focused", "workspace.renamed":
	default:
		regroup()
	}
	drainQueue()
	return 0
}

// publishAll publishes the workspaces named from the caches, and queues the
// descriptors they lack.
func publishAll(list wsList, ids []string, regen bool) {
	prs := loadSharedPRs()
	for _, id := range ids {
		w := collectWithPRs(list, id, prs)
		p := planAI(w)
		if p.key != "" && regen {
			os.Remove(aiCache(p.key))
			os.Remove(aiCache(p.key) + ".fail")
		}
		publish(w, p)
		republishPending(w, prs)
		if p.key != "" && !aiCached(p.key) && !aiCooling(p.key) {
			enqueue(id)
		}
	}
}

// stopTargets are the workspaces whose $stop this run refreshes.
func stopTargets(list wsList, ids []string, all bool) []string {
	if all {
		var every []string
		for _, w := range list.Result.Workspaces {
			every = append(every, w.ID)
		}
		return every
	}
	if len(ids) == 0 {
		return []string{workspaceFromEnv()}
	}
	return ids
}

// uniq keeps the first of each id, in order.
func uniq(ids []string) []string {
	seen := map[string]bool{}
	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
