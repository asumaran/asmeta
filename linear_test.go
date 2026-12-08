package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLinearAbbrev(t *testing.T) {
	cases := []struct{ name, typ, want string }{
		{"Triage", "triage", "tri"},
		{"Backlog", "backlog", "blog"},
		{"Todo", "unstarted", "todo"},
		{"In Progress", "started", "prog"},
		{"In Review", "started", "rev"},
		{"Code Review", "started", "rev"},
		{"Done", "completed", "done"},
		{"Canceled", "canceled", "canc"},
		{"Duplicate", "canceled", "canc"},
		{"Shipped", "completed", "done"},
		{"Ready", "unstarted", "todo"},
		{"Doing", "started", "prog"},
		{"Whatever", "", ""},
	}
	for _, c := range cases {
		if got := linearAbbrev(c.name, c.typ); got != c.want {
			t.Errorf("linearAbbrev(%q, %q) = %q, want %q", c.name, c.typ, got, c.want)
		}
	}
}

func TestLinearQuery(t *testing.T) {
	q, vars := linearQuery([]string{"SYF2-1", `we"ird`})
	if vars["k0"] != "SYF2-1" || vars["k1"] != `we"ird` || strings.Contains(q, `we"ird`) {
		t.Errorf("keys travel as variables: %v\n%s", vars, q)
	}
	for _, want := range []string{"$k1: String!", "i1: issue(id: $k1)", "url priority priorityLabel state { name type }", "parent { identifier }", "attachments { nodes { url sourceType } }"} {
		if !strings.Contains(q, want) {
			t.Errorf("query lacks %q:\n%s", want, q)
		}
	}
}

// linearServer answers issue queries from the fixture's nodes, by key. A key
// it does not know fails as Linear's non-null issue field does: an error
// naming its alias and data null for the whole answer.
func linearServer(t *testing.T) (*int32, *[]string) {
	t.Helper()
	data, err := os.ReadFile("testdata/linear_issues.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	nodes := map[string]json.RawMessage{}
	for _, raw := range fixture.Data {
		var n struct{ Identifier string }
		json.Unmarshal(raw, &n)
		nodes[n.Identifier] = raw
	}
	var calls int32
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		auth = append(auth, r.Header.Get("Authorization"))
		var req struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		out := map[string]any{}
		var errs []map[string]any
		for k, key := range req.Variables {
			alias := "i" + strings.TrimPrefix(k, "k")
			if n, ok := nodes[key]; ok {
				out[alias] = n
			} else {
				errs = append(errs, map[string]any{"message": "Entity not found: Issue", "path": []string{alias}})
			}
		}
		resp := map[string]any{"data": out}
		if len(errs) > 0 {
			resp = map[string]any{"data": nil, "errors": errs}
		}
		json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	prev := linearURL
	linearURL = srv.URL
	t.Cleanup(func() { linearURL = prev })
	return &calls, &auth
}

// linearSetup points the state dir and the asdev config at scratch files:
// syftdata has a Linear stack, me does not.
func linearSetup(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HERDR_PLUGIN_STATE_DIR", filepath.Join(root, "plugins", "asumaran.asmeta"))
	stateDir, linearTTL, focusThrottle = stateDirFor("asmeta"), 600, 120
	cfg := "---\nstacks:\n  syft:\n    issues: [linear]\n    linear:\n      refresh_every: 2h\n    github:\n      org: syftdata\n  mine:\n    github:\n      org: me\n---\n"
	path := filepath.Join(root, "asdev.local.md")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASDEV_CONFIG", path)
	t.Setenv("ASMETA_TICKET_KEYS", "SYF2")
	linearOrgsSet, linearOrgsLoaded = nil, false
	t.Cleanup(func() { linearOrgsSet, linearOrgsLoaded = nil, false })
	oldLive, oldSessions, oldRead := liveAgents, agentSessions, liveAgentsRead
	liveAgents, agentSessions, liveAgentsRead = map[string]bool{}, map[string]string{}, true
	t.Cleanup(func() { liveAgents, agentSessions, liveAgentsRead = oldLive, oldSessions, oldRead })
}

func linkedList(dirs ...string) wsList {
	list := wsList{}
	for i, dir := range dirs {
		list.Result.Workspaces = append(list.Result.Workspaces, wsEntry{
			ID: "w" + string(rune('1'+i)), Label: filepath.Base(dir),
			Worktree: &wsWorktree{CheckoutPath: dir, IsLinked: true},
		})
	}
	return list
}

func TestRefreshLinear(t *testing.T) {
	linearSetup(t)
	t.Setenv("LINEAR_API_KEY", "lin_test_key")
	calls, auth := linearServer(t)
	a := gitRepo(t, "syftdata/m", "SYF2-6837")
	b := gitRepo(t, "syftdata/m", "coder/syf2-6838-alerts")
	gone := gitRepo(t, "syftdata/m", "SYF2-9999")
	jira := gitRepo(t, "me/a", "SYF2-6837") // same key, a repo without a Linear stack
	list := linkedList(a, b, gone, jira)

	changed := refreshLinear(locateAll(list), false)
	sort.Strings(changed)
	if *calls != 2 || strings.Join(changed, " ") != "w1 w2" {
		t.Fatalf("one query, then the rest after the unknown key: calls=%d changed=%v", *calls, changed)
	}
	if (*auth)[0] != "lin_test_key" {
		t.Error("the personal key goes bare in Authorization")
	}
	li := linearLoad("SYF2-6837")
	if li == nil || li.Title != "Detect logins from a new country" || li.Parent != "SYF2-6800" ||
		strings.Join(li.PRs, " ") != "https://github.com/syftdata/m/pull/7281 https://github.com/other/repo/pull/3" {
		t.Fatalf("cache: %+v", li)
	}
	if linearLoad("SYF2-9999") != nil {
		t.Error("an unknown key has no issue")
	}
	if _, ok := fileAge(linearCache("SYF2-9999")); !ok {
		t.Error("an unknown key is cached, so it is not asked on every run")
	}

	w := collectWithPRs(list, "w1", emptySharedPRs())
	if w.jiraSummary != "Detect logins from a new country" || w.ticketState != "prog" || w.parent != "SYF2-6800" ||
		w.ticketURL != "https://linear.app/acme/issue/SYF2-6837/detect-logins-from-a-new-country" {
		t.Errorf("collect reads Linear: %+v", w)
	}
	if w2 := collectWithPRs(list, "w2", emptySharedPRs()); w2.ticketState != "rev" || w2.parent != "" {
		t.Errorf("a started state named review is rev: %+v", w2)
	}
	if w4 := collectWithPRs(list, "w4", emptySharedPRs()); w4.ticketState != "" || w4.jiraSummary != "" {
		t.Errorf("a repo without a Linear stack is not read from Linear: %+v", w4)
	}

	if refreshLinear(locateAll(list), false); *calls != 2 {
		t.Error("a fresh cache needs no query")
	}
	if changed := refreshLinear(locateAll(list), true); *calls != 4 || len(changed) != 0 {
		t.Errorf("forced asks again; nothing changed: calls=%d changed=%v", *calls, changed)
	}

	t.Setenv("LINEAR_API_KEY", "")
	if refreshLinear(locateAll(list), true) != nil || *calls != 4 {
		t.Error("without the key Linear is off")
	}
	if w := collectWithPRs(list, "w1", emptySharedPRs()); w.ticketState != "" || w.ticketURL != "" {
		t.Errorf("without the key the cache is not read either: %+v", w)
	}
}

func TestLinearLinkedPR(t *testing.T) {
	linearSetup(t)
	t.Setenv("LINEAR_API_KEY", "lin_test_key")
	linearServer(t)
	noGHMap(t)
	stubTokens(t, nil)
	repo := gitRepo(t, "syftdata/m", "SYF2-6837")
	list := linkedList(repo)
	stub := &ghStub{
		repos: map[string]map[string]string{"syftdata/m": {"SYF2-6837": "[]", "alfredo/auth-alerts": ""}},
		pulls: map[string]string{"syftdata/m#7281": `{"number":7281,"url":"https://github.com/syftdata/m/pull/7281","state":"OPEN","isDraft":true,"title":"feat: alerts","baseRefName":"main","headRefName":"alfredo/auth-alerts","updatedAt":"2026-12-01T10:00:00Z","headRepository":{"nameWithOwner":"syftdata/m"}}`},
	}
	stubGH(t, stub)

	ws := locateAll(list)
	refreshLinear(ws, false)
	changed := refreshPRsFor(locateAll(list), refreshAlways)
	if strings.Join(changed, " ") != "w1" {
		t.Fatalf("the linked PR is fetched by number and its space republished: %v calls=%+v", changed, stub.calls)
	}
	s := loadSharedPRs()
	if pr, _, _ := s.branch("syftdata/m", "alfredo/auth-alerts"); pr == nil || pr.Number != 7281 {
		t.Fatalf("the PR lands in the cache under its own branch: %+v", s.Branches)
	}
	w := collectWithPRs(list, "w1", s)
	if w.prNum != "7281" || w.prURL != "https://github.com/syftdata/m/pull/7281" || w.prLabel != "pr#7281 draft" {
		t.Errorf("resolvePR picks the PR Linear links: %+v", w)
	}
	pairs := pairsFor(locateAll(list), s)
	var branches []string
	for _, p := range pairs {
		if p.number != 0 {
			t.Errorf("a cached PR is no longer looked up by number: %+v", p)
		}
		branches = append(branches, p.branch)
	}
	if strings.Join(branches, " ") != "SYF2-6837 alfredo/auth-alerts" {
		t.Errorf("the linked PR's branch joins the regular query: %v", branches)
	}
	os.Remove(sharedPRFile())
}
