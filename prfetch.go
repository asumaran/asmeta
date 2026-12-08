package main

// The writer of the shared PR cache (prshare.go): one GitHub GraphQL query
// for every branch of every workspace. A branch's PR is looked up where PRs
// of that checkout are opened: the `upstream` remote when there is one (a
// fork), else `origin`; only PRs whose head repo is the checkout's origin
// count, so another fork's branch of the same name never matches. The newest
// open PR wins, else the newest one, as `gh pr view` picks.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	prQueryTimeout = 30 * time.Second
	// prChunk caps the branches of one query, to keep each query's cost
	// bounded; more branches are more queries in the same refresh.
	prChunk   = 100
	prBackoff = 5 * time.Minute
	// prLockWait is how long a refresh waits for another one to finish.
	prLockWait = 45 * time.Second
)

// prPair is one branch to look up: the checkout's origin (head), where its
// PRs are opened (base), the branch, and the workspaces on it. A pair with a
// number looks one PR up by its number instead (a PR Linear links to a
// ticket that the cache does not hold yet): its branch is "#<number>", a
// name no git branch has, and url is the PR's.
type prPair struct {
	head, base, branch string
	ids                []string
	number             int
	url                string
}

// pairOf is the pair of a located workspace's own branch, false when it
// has none.
func pairOf(w *workspace) (prPair, bool) {
	if w.path == "" || prSkipBranch(w.branch) {
		return prPair{}, false
	}
	return pairIn(w, w.branch)
}

// pairIn is the pair of branch in w's checkout, false when the checkout has
// no GitHub origin.
func pairIn(w *workspace, branch string) (prPair, bool) {
	head := strings.ToLower(githubSlug(w.path))
	if head == "" {
		return prPair{}, false
	}
	base := head
	if u := gitOut(w.path, "remote", "get-url", "upstream"); u != "" {
		if s := githubSlugFromURL(u); s != "" {
			base = strings.ToLower(s)
		}
	}
	return prPair{head: head, base: base, branch: branch, ids: []string{w.id}}, true
}

// deliverablePair is the pair of the aswork deliverable w's harness ref
// names, when that deliverable's work is on another branch of w's repo: a
// task's initial worktree (where the coordinator sits, and where a worker's
// record may land) stays on the task branch while the work, and its PR, are
// on the deliverable's branch. false when the ref names no deliverable, the
// deliverable's repo is another one, or its branch is w's own.
func deliverablePair(w *workspace) (prPair, bool) {
	if w.path == "" || w.harnessRef == "" {
		return prPair{}, false
	}
	d := deliverableForRef(w.harnessRef)
	if d == nil || d.branch == "" || d.branch == w.branch || prSkipBranch(d.branch) {
		return prPair{}, false
	}
	if !samePath(d.repo, orDefault(w.repoRoot, w.path)) {
		return prPair{}, false
	}
	return pairIn(w, d.branch)
}

// pairsOf are the pairs a workspace looks up: its own branch and, when it
// has them, its deliverable's and the cached branch that names its ticket.
func pairsOf(w *workspace, prs sharedPRs) []prPair {
	var out []prPair
	if p, ok := pairOf(w); ok {
		out = append(out, p)
	}
	if p, ok := deliverablePair(w); ok {
		out = append(out, p)
	}
	out = append(out, linearPairs(w, prs)...)
	if p, ok := ticketPair(w, prs); ok {
		out = append(out, p)
	}
	return out
}

var rePRURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/([0-9]+)$`)

// linearRepoPRs are the PRs Linear links to w's ticket that were opened in
// w's base repo, with their numbers.
func linearRepoPRs(w *workspace) (urls []string, numbers []int, base prPair) {
	li := linearOf(w)
	if li == nil || len(li.PRs) == 0 {
		return nil, nil, prPair{}
	}
	base, ok := pairIn(w, "")
	if !ok {
		return nil, nil, prPair{}
	}
	for _, u := range li.PRs {
		m := rePRURL.FindStringSubmatch(u)
		if m == nil || strings.ToLower(m[1]) != base.base {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		urls, numbers = append(urls, u), append(numbers, n)
	}
	return urls, numbers, base
}

// linearPRURL is the URL of the PR Linear links to w's ticket in w's repo:
// among the ones the cache holds, an open one first, else the newest; "" when
// the cache holds none.
func linearPRURL(w *workspace, prs sharedPRs) string {
	urls, _, _ := linearRepoPRs(w)
	best, bestURL := sharedPR{}, ""
	open := func(p sharedPR) bool { return p.State == "open" || p.State == "draft" }
	for _, u := range urls {
		pr, ok := prs.pull(u)
		if !ok {
			continue
		}
		if bestURL == "" || open(pr) && !open(best) ||
			open(pr) == open(best) && pr.UpdatedAt.After(best.UpdatedAt) {
			best, bestURL = pr, u
		}
	}
	return bestURL
}

// linearPairs keep the PRs Linear links to w's ticket fresh: a PR the cache
// holds is looked up by its branch (when it is not w's own), one it does not
// hold yet by its number. Once fetched it lands in the cache as a regular
// branch, as a ticket search's match does.
func linearPairs(w *workspace, prs sharedPRs) []prPair {
	urls, numbers, base := linearRepoPRs(w)
	var out []prPair
	for i, u := range urls {
		if pr, ok := prs.pull(u); ok {
			if pr.Head != w.branch && !prSkipBranch(pr.Head) {
				if p, ok := pairIn(w, pr.Head); ok {
					out = append(out, p)
				}
			}
			continue
		}
		p := base
		p.branch, p.number, p.url = "#"+strconv.Itoa(numbers[i]), numbers[i], u
		out = append(out, p)
	}
	return out
}

// locateAll locates every workspace of list, with its harness ref (the
// deliverable pair needs it, and locate leaves it out).
func locateAll(list wsList) []*workspace {
	out := make([]*workspace, 0, len(list.Result.Workspaces))
	for _, ws := range list.Result.Workspaces {
		w := locate(list, ws.ID)
		_, w.harnessRef = harnessFor(w.id, orDefault(w.path, w.cwd))
		out = append(out, w)
	}
	return out
}

// collectPairs are the deduplicated pairs of every workspace in list.
func collectPairs(list wsList) []prPair {
	return pairsFor(locateAll(list), loadSharedPRs())
}

// pairsFor are the deduplicated pairs of located workspaces.
func pairsFor(ws []*workspace, prs sharedPRs) []prPair {
	byKey := map[string]*prPair{}
	var keys []string
	for _, w := range ws {
		for _, p := range pairsOf(w, prs) {
			k := p.head + "\x00" + p.base + "\x00" + p.branch
			if cur, ok := byKey[k]; ok {
				cur.ids = append(cur.ids, w.id)
				continue
			}
			p := p
			byKey[k] = &p
			keys = append(keys, k)
		}
	}
	out := make([]prPair, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

type prNode struct {
	Number         int       `json:"number"`
	URL            string    `json:"url"`
	State          string    `json:"state"`
	IsDraft        bool      `json:"isDraft"`
	ReviewDecision string    `json:"reviewDecision"`
	Mergeable      string    `json:"mergeable"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	BaseRefName    string    `json:"baseRefName"`
	HeadRefName    string    `json:"headRefName"`
	UpdatedAt      time.Time `json:"updatedAt"`
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	// Commits is the head commit alone (last: 1), for its checks rollup.
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// checksRollup is the statusCheckRollup state of n's head commit, "" when
// the commit has no checks.
func (n prNode) checksRollup() string {
	if len(n.Commits.Nodes) == 0 || n.Commits.Nodes[0].Commit.StatusCheckRollup == nil {
		return ""
	}
	return n.Commits.Nodes[0].Commit.StatusCheckRollup.State
}

// prNodeFields are the fields of a prNode, in a pullRequests connection or
// a search.
const prNodeFields = "number url state isDraft reviewDecision mergeable title body baseRefName headRefName updatedAt headRepository { nameWithOwner }\n" +
	"        commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }"

// sharedOf is the cache entry of node n, a PR opened in base.
func sharedOf(base string, n *prNode) sharedPR {
	return sharedPR{
		Repo: base, Number: n.Number, Head: n.HeadRefName, Base: n.BaseRefName,
		State: sharedPRState(n.State, n.IsDraft), Review: sharedPRReview(n.ReviewDecision),
		Checks: sharedPRChecks(n.checksRollup()), Mergeable: sharedPRMergeable(n.Mergeable),
		Title: n.Title, Body: cutRunes(n.Body, 1500), UpdatedAt: n.UpdatedAt,
	}
}

// prQuery builds one query for pairs: an alias per base repo (rN) and per
// branch in it (bN), every value passed as a variable; a pair with a number
// is a pullRequest(number:) alias (pN; the number, an int this code parsed,
// is written in the query).
func prQuery(pairs []prPair) (query string, vars map[string]string, alias map[string][2]string) {
	vars = map[string]string{}
	alias = map[string][2]string{} // "rN.bM" or "rN.pM" -> base, branch
	repos := map[string][]string{}
	numbers := map[string]map[string]int{} // base -> "#N" -> N
	var bases []string
	for _, p := range pairs {
		if _, ok := repos[p.base]; !ok {
			bases = append(bases, p.base)
			repos[p.base] = nil
		}
		if !contains(repos[p.base], p.branch) {
			repos[p.base] = append(repos[p.base], p.branch)
		}
		if p.number > 0 {
			if numbers[p.base] == nil {
				numbers[p.base] = map[string]int{}
			}
			numbers[p.base][p.branch] = p.number
		}
	}
	sort.Strings(bases)
	var decl, body strings.Builder
	b := 0
	for r, base := range bases {
		owner, name, _ := strings.Cut(base, "/")
		vars[fmt.Sprintf("o%d", r)], vars[fmt.Sprintf("n%d", r)] = owner, name
		fmt.Fprintf(&decl, "$o%d: String!, $n%d: String!, ", r, r)
		fmt.Fprintf(&body, "  r%d: repository(owner: $o%d, name: $n%d) {\n", r, r, r)
		for _, branch := range repos[base] {
			if n, ok := numbers[base][branch]; ok {
				fmt.Fprintf(&body, "    p%d: pullRequest(number: %d) { "+prNodeFields+" }\n", b, n)
				alias[fmt.Sprintf("r%d.p%d", r, b)] = [2]string{base, branch}
				b++
				continue
			}
			vars[fmt.Sprintf("b%d", b)] = branch
			fmt.Fprintf(&decl, "$b%d: String!, ", b)
			fmt.Fprintf(&body, "    b%d: pullRequests(headRefName: $b%d, first: 10, states: [OPEN, MERGED, CLOSED], orderBy: {field: CREATED_AT, direction: DESC}) {\n"+
				"      nodes { "+prNodeFields+" }\n    }\n", b, b)
			alias[fmt.Sprintf("r%d.b%d", r, b)] = [2]string{base, branch}
			b++
		}
		body.WriteString("  }\n")
	}
	query = "query(" + strings.TrimSuffix(decl.String(), ", ") + ") {\n" + body.String() + "}"
	return query, vars, alias
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// ghGraphQL runs one query, as token's account when token is not empty (it
// overrides any ambient GH_TOKEN). gh exits non-zero when the answer carries
// errors, but still prints the data it got, so stdout is returned either way.
var ghGraphQL = func(ctx context.Context, query string, vars map[string]string, token string) (stdout []byte, stderr string, err error) {
	args := []string{"api", "graphql", "-f", "query=" + query}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-f", k+"="+vars[k])
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	if token != "" {
		cmd.Env = append(os.Environ(), "GH_TOKEN="+token)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.Bytes(), errb.String(), err
}

// prResult is what one refresh learned.
type prResult struct {
	checks map[string]sharedPRCheck // by head repo
	// accounts has an entry per account whose group actually queried;
	// groups skipped by a backoff or a missing token leave none.
	accounts map[string]prAccountResult
	// tokens caches each account's resolved gh token for the duration of one
	// refresh so follow-up ticket searches do not run `gh auth token` again.
	tokens map[string]string
}

// prAccountResult is how one account's queries went.
type prAccountResult struct {
	ok          bool // some repo answered
	rateLimited bool
}

// pick is the PR of pair among the nodes of its alias.
func pick(p prPair, nodes []prNode) *prNode {
	var first *prNode
	for i := range nodes {
		n := &nodes[i]
		if n.HeadRepository == nil || strings.ToLower(n.HeadRepository.NameWithOwner) != p.head {
			continue
		}
		if n.State == "OPEN" {
			return n
		}
		if first == nil {
			first = n
		}
	}
	return first
}

// groupPairsByAccount splits pairs by the account that sees each pair's base
// org (the segment before "/"). Key "" is the group with no mapped account
// (no map, or no default): it queries as the active account, token-less.
// order is sorted so refreshes and tests are deterministic.
func groupPairsByAccount(pairs []prPair, orgs map[string]string, def string) (groups map[string][]prPair, order []string) {
	groups = map[string][]prPair{}
	for _, p := range pairs {
		org, _, _ := strings.Cut(p.base, "/")
		account := accountFor(orgs, def, org)
		if _, ok := groups[account]; !ok {
			order = append(order, account)
		}
		groups[account] = append(groups[account], p)
	}
	sort.Strings(order)
	return groups, order
}

// accountTag names an account in a log line; the token-less group has none.
func accountTag(account string) string {
	if account == "" {
		return ""
	}
	return fmt.Sprintf(" (account %s)", account)
}

// baseList is the deduplicated base repos of pairs, sorted, for log lines.
func baseList(pairs []prPair) string {
	seen := map[string]bool{}
	var bases []string
	for _, p := range pairs {
		if !seen[p.base] {
			seen[p.base] = true
			bases = append(bases, p.base)
		}
	}
	sort.Strings(bases)
	return strings.Join(bases, ", ")
}

// fetchPRs looks every pair up: pairs grouped by account (the shared
// org→account map), one token per account per refresh, prChunk pairs per
// query. A group whose account is in backoff or has no token is skipped with
// a log line; a skipped or failed repo is left out of the result, so its
// cached entries stay as they were.
func fetchPRs(pairs []prPair, backoff map[string]time.Time) prResult {
	res := prResult{
		checks:   map[string]sharedPRCheck{},
		accounts: map[string]prAccountResult{},
		tokens:   map[string]string{},
	}
	orgs, def := loadGHAccounts()
	groups, order := groupPairsByAccount(pairs, orgs, def)
	for _, account := range order {
		group := groups[account]
		if until, ok := backoff[account]; ok && time.Now().Before(until) {
			logf("pr refresh%s: rate-limit backoff until %s; skipped %s",
				accountTag(account), until.Format(time.RFC3339), baseList(group))
			continue
		}
		token := ""
		if account != "" {
			tok, err := ghAuthToken(context.Background(), account)
			if err != nil {
				logf("pr refresh: %v; skipped %s", err, baseList(group))
				continue
			}
			token = tok
			res.tokens[account] = tok
		}
		res.accounts[account] = fetchGroup(account, token, group, res.checks)
	}
	return res
}

// fetchGroup runs one account's queries, accumulating into checks (a head
// repo seen by two groups accumulates branches, never replaces them).
func fetchGroup(account, token string, pairs []prPair, checks map[string]sharedPRCheck) prAccountResult {
	var ar prAccountResult
	noAccess := map[string]bool{}
	for start := 0; start < len(pairs); start += prChunk {
		chunk := pairs[start:min(start+prChunk, len(pairs))]
		query, vars, alias := prQuery(chunk)
		ctx, cancel := context.WithTimeout(context.Background(), prQueryTimeout)
		out, stderr, err := ghGraphQL(ctx, query, vars, token)
		cancel()
		var resp struct {
			Data   map[string]map[string]json.RawMessage `json:"data"`
			Errors []struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"errors"`
		}
		if jerr := json.Unmarshal(out, &resp); jerr != nil || resp.Data == nil {
			if strings.Contains(strings.ToLower(stderr), "rate limit") {
				ar.rateLimited = true
			}
			logf("pr query failed%s: %s", accountTag(account),
				orDefault(strings.TrimSpace(firstLineOf(stderr)), fmt.Sprint(err)))
			continue
		}
		for _, e := range resp.Errors {
			if e.Type == "RATE_LIMITED" {
				ar.rateLimited = true
			}
		}
		for key, ab := range alias {
			r, b, _ := strings.Cut(key, ".")
			repo := resp.Data[r]
			if repo == nil {
				// this repo failed (gone, no access): keep what was cached
				noAccess[ab[0]] = true
				continue
			}
			raw, ok := repo[b]
			if !ok {
				continue
			}
			if strings.HasPrefix(b, "p") {
				// one PR by its number: kept only when its head is the
				// pair's origin, then cached under its own branch
				var n *prNode
				if json.Unmarshal(raw, &n) != nil {
					continue
				}
				ar.ok = true
				for _, p := range chunk {
					if p.base != ab[0] || p.branch != ab[1] || n == nil || n.URL == "" ||
						n.HeadRepository == nil || strings.ToLower(n.HeadRepository.NameWithOwner) != p.head {
						continue
					}
					c, ok := checks[p.head]
					if !ok {
						c = sharedPRCheck{Branches: map[string]string{}, Pulls: map[string]sharedPR{}}
						checks[p.head] = c
					}
					c.Branches[n.HeadRefName] = n.URL
					c.Pulls[n.URL] = sharedOf(p.base, n)
				}
				continue
			}
			var conn *struct{ Nodes []prNode }
			if json.Unmarshal(raw, &conn) != nil || conn == nil {
				continue
			}
			ar.ok = true
			for _, p := range chunk {
				if p.base != ab[0] || p.branch != ab[1] {
					continue
				}
				c, ok := checks[p.head]
				if !ok {
					c = sharedPRCheck{Branches: map[string]string{}, Pulls: map[string]sharedPR{}}
					checks[p.head] = c
				}
				n := pick(p, conn.Nodes)
				if n == nil {
					c.Branches[p.branch] = ""
					continue
				}
				c.Branches[p.branch] = n.URL
				c.Pulls[n.URL] = sharedOf(p.base, n)
			}
		}
	}
	if len(noAccess) > 0 {
		var bases []string
		for b := range noAccess {
			bases = append(bases, b)
		}
		sort.Strings(bases)
		logf("pr refresh%s: no access to %s; cached entries kept",
			accountTag(account), strings.Join(bases, ", "))
	}
	return ar
}

func firstLineOf(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

// prFacts is what a workspace shows of its PR, to tell which ones changed.
func prFacts(s sharedPRs, p prPair) string {
	var pr *sharedPR
	if p.number > 0 {
		if got, ok := s.pull(p.url); ok {
			pr = &got
		}
	} else {
		pr, _, _ = s.branch(p.head, p.branch)
	}
	if pr == nil {
		return ""
	}
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s\x00%s", pr.Number, pr.State, pr.Review, pr.Checks, pr.Mergeable, pr.Title)
}

// refreshMode says when a trigger queries GitHub.
type refreshMode int

const (
	refreshIfStale refreshMode = iota // only when a branch is missing or older than the focus throttle
	refreshAlways                     // unless the backoff after a rate limit is on
	refreshForced                     // always
)

// refreshPRs brings prs.json up to date for every workspace of list and
// returns the workspaces whose PR changed. Requests that arrive while a
// refresh runs wait for it and use its answer instead of querying again.
func refreshPRs(list wsList, mode refreshMode) []string {
	return refreshPRsFor(locateAll(list), mode)
}

// refreshPRsFor is refreshPRs for already located workspaces (locateAll).
func refreshPRsFor(ws []*workspace, mode refreshMode) []string {
	requested := time.Now()
	initial := loadSharedPRs()
	pairs := pairsFor(ws, initial)
	if len(pairs) == 0 {
		return nil
	}
	if mode == refreshIfStale && !prsStale(initial, pairs, requested) {
		return nil
	}
	unlock, err := lockSharedPRs(prLockWait)
	if err != nil {
		logf("%v", err)
		return nil
	}
	defer unlock()
	cur := loadSharedPRs()
	if cur.LastQueryStartedAt.After(requested) {
		return nil // another refresh queried after this request; it republished what changed
	}
	var backoff map[string]time.Time
	if mode != refreshForced {
		backoff = cur.AccountBackoff
	}
	before := map[string]string{}
	for _, p := range pairs {
		before[p.head+"\x00"+p.branch] = prFacts(cur, p)
	}
	queryStarted := time.Now()
	res := fetchPRs(pairs, backoff)
	if len(res.accounts) == 0 {
		return nil // every group skipped (backoff, no token): nothing queried
	}
	cur.LastQueryStartedAt = queryStarted
	now := time.Now()
	cur.merge(res.checks, now)
	// Spaces still without a PR look one up by their ticket (ticketpr.go).
	found := searchTicketPRs(ticketSearches(ws, cur, mode == refreshForced, now), backoff, res.accounts, res.tokens)
	cur.merge(found.checks, time.Now())
	for account, ar := range res.accounts {
		switch {
		case ar.rateLimited:
			if cur.AccountBackoff == nil {
				cur.AccountBackoff = map[string]time.Time{}
			}
			cur.AccountBackoff[account] = now.Add(prBackoff)
		case ar.ok:
			delete(cur.AccountBackoff, account)
		}
	}
	if len(cur.AccountBackoff) == 0 {
		cur.AccountBackoff = nil
	}
	if err := cur.save(); err != nil {
		logf("%v", err)
		return nil
	}
	var changed []string
	for _, p := range pairs {
		if prFacts(cur, p) != before[p.head+"\x00"+p.branch] {
			changed = append(changed, p.ids...)
		}
	}
	return append(changed, found.ids...)
}

// prsStale: some pair was never checked, or not within the focus throttle.
func prsStale(s sharedPRs, pairs []prPair, now time.Time) bool {
	for _, p := range pairs {
		if p.number > 0 {
			if _, ok := s.pull(p.url); !ok {
				return true
			}
			continue
		}
		_, checked, at := s.branch(p.head, p.branch)
		if !checked || now.Sub(at) >= time.Duration(focusThrottle)*time.Second {
			return true
		}
	}
	return false
}
