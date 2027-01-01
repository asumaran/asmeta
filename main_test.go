package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The expectations below were produced by the bash plugin this port
// replaces (sed, perl, jq, shasum), so the Go code is pinned to its output.

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"fix(eshop|seo): [ESHOP-2562], quitar euskera": "quitar euskera",
		"feat!: ESHOP-1 add x":                         "add x",
		"ESHOP-2567, remove basque":                    "remove basque",
		"Plain title":                                  "Plain title",
	}
	for in, want := range cases {
		if got := describe(in); got != want {
			t.Errorf("describe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanDescriptor(t *testing.T) {
	answer := "  \n> \"**Arreglar el checkout de tarjetas de crédito.**\"\nmás\n"
	if got := cleanDescriptor(answer, 24); got != `> "**Arreglar el` {
		t.Errorf("got %q", got)
	}
	if got := cleanDescriptor("\"Arreglar checkout.\"\n", 40); got != "Arreglar checkout" {
		t.Errorf("got %q", got)
	}
	if got := cleanDescriptor("Supercalifragilisticoespialidoso", 10); got != "Supercalif" {
		t.Errorf("one long word is cut: %q", got)
	}
	if got := cleanDescriptor(" \n\n", 10); got != "" {
		t.Errorf("blank answer: %q", got)
	}
	if got := cleanDescriptor("Respuestas en mayúscula inicial, sin formato extra", 34); got != "Respuestas en mayúscula inicial" {
		t.Errorf("the cut must not leave a comma: %q", got)
	}
}

func TestTaggedDescriptor(t *testing.T) {
	talk := "Respuesta de una sola línea, sin formato extra.\n\n<descriptor>Primera</descriptor>\nCorrijo:\n<descriptor>Respuesta completa en LinkedIn</descriptor>\n"
	if got, ok := taggedDescriptor(talk); !ok || got != "Respuesta completa en LinkedIn" {
		t.Errorf("the last tag is the answer: %q %v", got, ok)
	}
	if _, ok := taggedDescriptor("Respuesta de una sola línea, sin formato extra."); ok {
		t.Error("an answer without the tag is no descriptor")
	}
}

func TestGenerateRetries(t *testing.T) {
	stateDir = t.TempDir()
	t.Setenv("ASMETA_LANG", "es")
	defer func(f func(string) string) { askModel = f }(askModel)
	w := &workspace{id: "w1", branch: "b"}

	var prompts []string
	answers := []string{"Hablo de las reglas, sin etiqueta", "<descriptor>Arreglar checkout</descriptor>"}
	askModel = func(p string) string {
		prompts = append(prompts, p)
		return answers[len(prompts)-1]
	}
	if !generate(w, aiPlan{key: "k1", limit: 34, prompt: "P"}) || readText(aiCache("k1")) != "Arreglar checkout" {
		t.Errorf("an untagged answer is asked again: %q", readText(aiCache("k1")))
	}

	prompts = nil
	answers = []string{"<descriptor>Solicitudes LinkedIn con respuesta completa</descriptor>", "<descriptor>Respuesta completa en LinkedIn</descriptor>"}
	if !generate(w, aiPlan{key: "k2", limit: 34, prompt: "P", spanish: true}) || readText(aiCache("k2")) != "Respuesta completa en LinkedIn" {
		t.Errorf("a long answer is asked again: %q", readText(aiCache("k2")))
	}
	if len(prompts) != 2 || !strings.Contains(prompts[1], "tiene 43 caracteres y el máximo es 34") {
		t.Errorf("the second try says how long the first was: %q", prompts)
	}

	prompts = nil
	answers = []string{"nada", "tampoco"}
	if generate(w, aiPlan{key: "k3", limit: 34, prompt: "P"}) || aiCached("k3") || !aiCooling("k3") {
		t.Error("two untagged answers are a failure, never a cached descriptor")
	}
}

func TestPlanAIKeyAndPrompt(t *testing.T) {
	t.Setenv("ASMETA_LANG", "es")
	defer func(f func() []string) { claudeHomes = f }(claudeHomes)
	claudeHomes = func() []string { return nil }
	w := &workspace{id: "w1", path: "/x", linked: true, branch: "feat/x", prNum: "12",
		prTitle: "feat: añadir X", jiraSummary: "Summary", jiraDesc: "Desc", ticket: "ESHOP-1"}
	p := planAI(w)
	if p.limit != titleMax {
		t.Errorf("limit = %d, want %d", p.limit, titleMax)
	}
	if !strings.HasPrefix(p.prompt, "Resume en un descriptor muy corto, en español,") ||
		!strings.Contains(p.prompt, "como máximo 40 caracteres") ||
		!strings.HasSuffix(p.prompt, "<datos>\nTítulo del PR: feat: añadir X\nTicket ESHOP-1: Summary\nBranch: feat/x\n</datos>") {
		t.Errorf("prompt = %q", p.prompt)
	}
	// Ticket descriptions are not part of the descriptor when a title exists: editing them rewords nothing.
	edited := *w
	edited.jiraDesc = "another description"
	if q := planAI(&edited); q.key != p.key || q.prompt != p.prompt {
		t.Error("a ticket description edit must not change the key or the prompt")
	}
	retitled := *w
	retitled.prTitle = "feat: añadir Y"
	if planAI(&retitled).key == p.key {
		t.Error("a new PR title must change the key")
	}

	// Unset is English, and so is naming it.
	t.Setenv("ASMETA_LANG", "")
	q := planAI(w)
	if q.key == p.key || !strings.HasPrefix(q.prompt, "Sum up in a very short descriptor, in English,") ||
		!strings.HasSuffix(q.prompt, "<data>\nPR title: feat: añadir X\nTicket ESHOP-1: Summary\nBranch: feat/x\n</data>") {
		t.Errorf("the default is English: %s %q", q.key, q.prompt)
	}
	t.Setenv("ASMETA_LANG", "English")
	if named := planAI(w); named.key != q.key || named.prompt != q.prompt {
		t.Error("ASMETA_LANG=English is the default")
	}
	t.Setenv("ASMETA_LANG", "Português")
	if pt := planAI(w); pt.key == q.key || pt.key == p.key || !strings.HasPrefix(pt.prompt, "Sum up in a very short descriptor, in Português,") {
		t.Errorf("another language must change the key and the prompt: %s %q", pt.key, pt.prompt)
	}
	t.Setenv("ASMETA_LANG", "es")

	if planAI(&workspace{path: "/x", linked: false, prNum: "1"}).key != "" {
		t.Error("a main checkout gets no descriptor")
	}

	// No PR and a ticket asmeta cannot read: the aswork task's title.
	task := planAI(&workspace{path: "/x", linked: true, branch: "syf2-1", ticket: "SYF2-1", taskTitle: "Show the full reply"})
	if !strings.Contains(task.prompt, "\nTarea: Show the full reply\nBranch: syf2-1\n</datos>") {
		t.Errorf("prompt = %q", task.prompt)
	}
}

func TestPlanAIIntent(t *testing.T) {
	t.Setenv("ASMETA_LANG", "es")
	defer func(f func() []string) { claudeHomes = f }(claudeHomes)
	home, checkout := t.TempDir(), t.TempDir()
	claudeHomes = func() []string { return []string{home} }
	dir := filepath.Join(home, "projects", sessionDirName(checkout))
	os.MkdirAll(dir, 0o755)
	later := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","message":{"content":"otra cosa, después"}}` + "\n"
	first := `{"type":"mode"}` + "\n" +
		`{"type":"user","isMeta":true,"timestamp":"2026-11-24T09:00:00Z","message":{"content":"meta"}}` + "\n" +
		`{"type":"user","timestamp":"2026-11-24T09:00:01Z","message":{"content":"<command-name>/clear</command-name>"}}` + "\n" +
		`{"type":"user","timestamp":"2026-11-24T09:00:02Z","message":{"content":[{"type":"tool_result","content":"x"}]}}` + "\n" +
		`{"type":"user","timestamp":"2026-11-24T09:00:03Z","message":{"content":[{"type":"text","text":"quiero cerrar la excepción\nde auto mode en cd"}]}}` + "\n"
	os.WriteFile(filepath.Join(dir, "b.jsonl"), []byte(later), 0o644)
	os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte(first), 0o644)
	noTS := `{"type":"user","message":{"content":"sin timestamp"}}` + "\n"
	os.WriteFile(filepath.Join(dir, "c.jsonl"), []byte(noTS), 0o644)

	w := &workspace{id: "w1", path: checkout, linked: true, branch: "claude-automode"}
	p := planAI(w)
	if p.key == "" || !strings.Contains(p.prompt, "\nPedido inicial: quiero cerrar la excepción de auto mode en cd\nBranch: claude-automode\n</datos>") {
		t.Errorf("the first prompt of the earliest session: %q", p.prompt)
	}

	os.WriteFile(filepath.Join(checkout, "HANDOFF.md"), []byte("\n# HANDOFF: new skill `syft-spec-review`\n\nRepo: x\n"), 0o644)
	h := planAI(w)
	if h.key == p.key || !strings.Contains(h.prompt, "\nPedido inicial: new skill `syft-spec-review`\n") {
		t.Errorf("a handoff heading comes before the session: %q", h.prompt)
	}

	// A title always wins: the request is not even read into the prompt.
	titled := *w
	titled.ticket, titled.jiraSummary = "ESHOP-1", "Summary"
	if q := planAI(&titled); strings.Contains(q.prompt, "Pedido inicial") {
		t.Errorf("a ticket summary leaves the request out: %q", q.prompt)
	}
}

func TestTokensForAndReportArgs(t *testing.T) {
	stateDir = t.TempDir()
	w := &workspace{id: "w1", label: "eshop-2562", path: "/x", linked: true, branch: "feat/ESHOP-2562",
		ticket: "ESHOP-2562", parent: "ESHOP-2500", prNum: "12", prLabel: "pr#12 draft", prState: "draft",
		prTitle: "fix(eshop): ESHOP-2562 quitar euskera", jiraSummary: "Quitar euskera",
		prURL: "https://github.com/me/a/pull/12", ticketURL: "https://jira.example/browse/ESHOP-2562",
		harness: "es-2562-a", harnessRef: "ESHOP-2562#A", sessionID: "4f2a9c1e-1111-2222-3333-444455556666"}
	tokens := tokensFor(w, aiPlan{})
	want := map[string]string{
		"title": "quitar euskera", "desc": "quitar euskera", "ticket": "ESHOP-2562",
		"parent": "↳ ESHOP-2500", "pr": "pr#12 draft", "pr_state": "draft", "ref": "",
		"harness": "es-2562-a", "harness_ref": "ESHOP-2562#A", "ticket_state": "",
		"ticket_url": "https://jira.example/browse/ESHOP-2562", "pr_url": "https://github.com/me/a/pull/12",
		"session": "4f2a9c1e", "session_id": "4f2a9c1e-1111-2222-3333-444455556666",
	}
	for name, v := range want {
		if tokens[name] != v {
			t.Errorf("tokens[%q] = %q, want %q", name, tokens[name], v)
		}
	}
	args := strings.Join(reportArgs("w1", tokens, tokenNames), " ")
	// what publish built before the token set was a value of its own
	wantArgs := "workspace report-metadata w1 --source asumaran.asmeta" +
		" --token title=quitar euskera --token desc=quitar euskera --token ticket=ESHOP-2562" +
		" --clear-token ticket_state --clear-token ticket_state_name --clear-token ticket_priority --token ticket_url=https://jira.example/browse/ESHOP-2562" +
		" --token parent=↳ ESHOP-2500 --token pr=pr#12 draft --token pr_state=draft" +
		" --token pr_url=https://github.com/me/a/pull/12 --clear-token ref" +
		" --token harness=es-2562-a --token harness_ref=ESHOP-2562#A" +
		" --token session=4f2a9c1e --token session_id=4f2a9c1e-1111-2222-3333-444455556666 --clear-token gone" +
		" --token sep=" + strings.TrimSpace(strings.Repeat("· ", 20)) +
		" --token pr_num=pr#12 --token pr_status=draft --clear-token pr_checks" +
		" --clear-token ticket_state_linear --clear-token ticket_state_jira --clear-token coder"
	if args != wantArgs {
		t.Errorf("args =\n%s\nwant\n%s", args, wantArgs)
	}

	linear := tokensFor(&workspace{id: "w7", label: "wt", path: "/x", linked: true, branch: "SYF2-6837",
		ticket: "SYF2-6837", ticketTracker: "linear", ticketState: "prog", ticketStateName: "In Progress", jiraSummary: "Detect logins from a new country",
		ticketURL: "https://linear.app/syft/issue/SYF2-6837"}, aiPlan{})
	if linear["ticket"] != "SYF2-6837" || linear["ticket_state"] != "prog" || linear["ticket_state_name"] != "In Progress" ||
		linear["ticket_url"] != "https://linear.app/syft/issue/SYF2-6837" || linear["title"] != "Detect logins from a new country" {
		t.Errorf("a Linear ticket carries its state glued to the key: %v", linear)
	}
	if linear["ticket_state_linear"] != "In Progress" || linear["ticket_state_jira"] != "" {
		t.Errorf("a Linear state goes under the Linear token only: %v", linear)
	}
	jira := tokensFor(&workspace{id: "w8", label: "wt", path: "/x", linked: true, branch: "ESHOP-3927",
		ticket: "ESHOP-3927", ticketTracker: "jira", ticketState: "prog", ticketStateName: "Validating", ticketPriority: "Medium"}, aiPlan{})
	if jira["ticket_state"] != "prog" || jira["ticket_state_name"] != "Validating" || jira["ticket_priority"] != "Medium" ||
		jira["ticket_state_jira"] != "Validating" || jira["ticket_state_linear"] != "" {
		t.Errorf("a Jira state goes under the Jira token only: %v", jira)
	}

	parked := tokensFor(&workspace{id: "w4", label: "martech-dashboard", path: "/x", linked: false,
		branch: "claude/devbox-readme", prNum: "6422", prLabel: "pr#6422 merged", prState: "merged",
		prURL: "https://github.com/syftdata/martech-dashboard/pull/6422"}, aiPlan{})
	if parked["pr"] != "" || parked["pr_state"] != "" || parked["pr_url"] != "" || parked["title"] != "martech-dashboard" {
		t.Errorf("a main checkout parked on a merged PR's branch shows no PR: %v", parked)
	}
	open := tokensFor(&workspace{id: "w5", label: "repo", path: "/x", linked: false,
		branch: "feat/x", prNum: "7", prLabel: "pr#7 draft", prState: "draft"}, aiPlan{})
	if open["pr"] != "pr#7 draft" || open["pr_state"] != "draft" {
		t.Errorf("a main checkout keeps an open or draft PR: %v", open)
	}
	linkedMerged := tokensFor(&workspace{id: "w6", label: "wt", path: "/x", linked: true,
		branch: "feat/y", prNum: "8", prLabel: "pr#8 merged", prState: "merged", prTitle: "feat: y"}, aiPlan{})
	if linkedMerged["pr"] != "pr#8 merged" || linkedMerged["pr_state"] != "merged" {
		t.Errorf("a linked worktree keeps its merged PR: %v", linkedMerged)
	}

	bare := tokensFor(&workspace{id: "w2", label: "scratch"}, aiPlan{})
	if got := strings.Join(reportArgs("w2", bare, tokenNames), " "); got != "workspace report-metadata w2 --source asumaran.asmeta"+
		" --token title=scratch --clear-token desc --clear-token ticket --clear-token ticket_state --clear-token ticket_state_name --clear-token ticket_priority"+
		" --clear-token ticket_url --clear-token parent"+
		" --clear-token pr --clear-token pr_state --clear-token pr_url --clear-token ref"+
		" --clear-token harness --clear-token harness_ref --clear-token session --clear-token session_id --clear-token gone --clear-token sep"+
		" --clear-token pr_num --clear-token pr_status --clear-token pr_checks"+
		" --clear-token ticket_state_linear --clear-token ticket_state_jira --clear-token coder" {
		t.Errorf("no checkout: %s", got)
	}

	coord := tokensFor(&workspace{id: "w3", label: "task: ESHOP-1270",
		harness: "es-1270", harnessRef: "ESHOP-1270"}, aiPlan{})
	if coord["harness"] != "es-1270" || coord["harness_ref"] != "ESHOP-1270" || coord["title"] != "task: ESHOP-1270" {
		t.Errorf("coordinator without checkout: %v", coord)
	}
}

func TestIdentityOf(t *testing.T) {
	cases := []struct {
		w    *workspace
		want string
	}{
		{&workspace{path: "/repo", branch: "feat/x"}, "/repo\nfeat/x"},
		// No branch (a coordinator space, a non-git cwd): no trailing
		// newline, so it matches what readText gives back after writeText.
		{&workspace{cwd: "/work/KEY"}, "/work/KEY"},
		// A branch switch in the same checkout changes the identity.
		{&workspace{path: "/repo", branch: "main"}, "/repo\nmain"},
		// A new Claude session (a /clear) changes it too.
		{&workspace{path: "/repo", branch: "main", sessionID: "s2"}, "/repo\nmain\ns2"},
	}
	for _, c := range cases {
		if got := identityOf(c.w); got != c.want {
			t.Errorf("identityOf(%+v) = %q, want %q", c.w, got, c.want)
		}
	}
	dir := t.TempDir()
	stateDir = dir
	w := &workspace{id: "wid", path: "/repo", branch: "feat/x"}
	os.MkdirAll(dir+"/identity", 0o755)
	writeText(identityFile(w.id), identityOf(w))
	if readText(identityFile(w.id)) != identityOf(w) {
		t.Error("a written identity must read back equal")
	}
	w.branch = "main"
	if readText(identityFile(w.id)) == identityOf(w) {
		t.Error("a branch switch must change the identity")
	}
}

func TestPublishedCacheRoundTrip(t *testing.T) {
	stateDir = t.TempDir()
	tokens := map[string]string{"title": "quitar euskera", "ticket": "ESHOP-2562"}
	writeJSONFile(publishedCache("w1"), tokens)
	var got map[string]string
	readJSONFile(publishedCache("w1"), &got)
	if got["title"] != tokens["title"] || got["ticket"] != tokens["ticket"] {
		t.Errorf("got %v", got)
	}
	if strings.Join(reportArgs("w1", got, tokenNames), " ") != strings.Join(reportArgs("w1", tokens, tokenNames), " ") {
		t.Error("a replay must say what the publish said")
	}
}

func TestWorkspaceFromEnv(t *testing.T) {
	t.Setenv("HERDR_WORKSPACE_ID", "")
	t.Setenv("HERDR_PLUGIN_CONTEXT_JSON", "")
	t.Setenv("HERDR_PLUGIN_EVENT_JSON", `{"event":"x","data":{"workspace_id":"w9","previous":{"workspace_id":"w1"}}}`)
	if got := workspaceFromEnv(); got != "w9" {
		t.Errorf("got %q", got)
	}
	t.Setenv("HERDR_PLUGIN_EVENT_JSON", `{"z":{"workspace_id":"first"},"a":{"workspace_id":"second"}}`)
	if got := workspaceFromEnv(); got != "first" {
		t.Errorf("document order, not key order: %q", got)
	}
	t.Setenv("HERDR_WORKSPACE_ID", "env")
	if got := workspaceFromEnv(); got != "env" {
		t.Errorf("got %q", got)
	}
}

func TestADFText(t *testing.T) {
	doc := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hola"},{"text":"mundo","type":"text"}]},{"type":"paragraph","content":[{"type":"text","text":"fin"}]}]}`
	if got := strings.Join(parseOrdered([]byte(doc)).stringsUnder("text"), " "); got != "Hola mundo fin" {
		t.Errorf("got %q", got)
	}
}

func TestRegroupPlan(t *testing.T) {
	data, err := os.ReadFile("testdata/regroup.json")
	if err != nil {
		t.Fatal(err)
	}
	var list wsList
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range regroupPlan(list) {
		got = append(got, m.key+"\t"+strings.Join(m.sorted, " ")+"\t"+m.anchor)
	}
	// what the bash plugin's jq program prints for the same list
	want := []string{"/r/front/.git\tc d b a\tother", "/r/lone/.git\th g\t"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("plan =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The label asmeta gives a space it controls is given back when the space
// stops being its own (its pane moved to another checkout), and only then:
// a label the user typed since stays.
func TestMaybeRenameAndReleaseLabel(t *testing.T) {
	stateDir = t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	herdrScript(t, `echo "$@" >> `+log)
	renames := func() string {
		data, _ := os.ReadFile(log)
		os.Remove(log)
		return chomp(string(data))
	}

	w := &workspace{id: "wEV", label: "feat-92-ui-polish", path: "/wt/convokia/feat-92-ui-polish", linked: true}
	maybeRename(w, "Pulido de UI con shadcn/ui")
	if got := renames(); got != "workspace rename wEV Pulido de UI con shadcn/ui" {
		t.Errorf("a linked worktree takes its title as label: %q", got)
	}
	if w.label != "Pulido de UI con shadcn/ui" || readText(renamedFile("wEV")) != "Pulido de UI con shadcn/ui" {
		t.Errorf("the label set is remembered: label %q, file %q", w.label, readText(renamedFile("wEV")))
	}
	maybeRename(w, "Pulido de UI con shadcn/ui")
	if got := renames(); got != "" {
		t.Errorf("a label that already matches is left alone: %q", got)
	}
	releaseLabel(w)
	if got := renames(); got != "" {
		t.Errorf("a space still controlled keeps its label: %q", got)
	}

	// The pane cd'd to a main checkout: the space is that checkout's now.
	w.path, w.linked = "/Developer/asgotoissues", false
	releaseLabel(w)
	if got := renames(); got != "workspace rename wEV asgotoissues" {
		t.Errorf("a released space gets herdr's own label back: %q", got)
	}
	if w.label != "asgotoissues" || readText(renamedFile("wEV")) != "" {
		t.Errorf("after the release: label %q, file %q", w.label, readText(renamedFile("wEV")))
	}
	releaseLabel(w)
	if got := renames(); got != "" {
		t.Errorf("released once: %q", got)
	}

	// A label typed by hand on a space asmeta still owns stays, title change or not.
	typed := &workspace{id: "w5", label: "wt", path: "/wt/e", linked: true}
	maybeRename(typed, "a title")
	renames()
	typed.label = "[RC] a title"
	maybeRename(typed, "another title")
	if got := renames(); got != "" || typed.label != "[RC] a title" {
		t.Errorf("a hand-typed label on a controlled space stays: %q, label %q", got, typed.label)
	}

	// A label typed by hand since is the user's.
	hand := &workspace{id: "w2", label: "wt", path: "/wt/a", linked: true}
	maybeRename(hand, "a title")
	renames()
	hand.label, hand.path, hand.linked = "mine", "/Developer/b", false
	releaseLabel(hand)
	if got := renames(); got != "" || hand.label != "mine" || readText(renamedFile("w2")) != "" {
		t.Errorf("a hand-typed label stays: %q, label %q, file %q", got, hand.label, readText(renamedFile("w2")))
	}

	// A space asmeta never renamed is never touched, stale label or not.
	other := &workspace{id: "w3", label: "whatever", path: "/Developer/c"}
	releaseLabel(other)
	if got := renames(); got != "" {
		t.Errorf("never renamed, never released: %q", got)
	}

	// Herdr's own label is the folder; a space with nowhere to sit keeps its name.
	nowhere := &workspace{id: "w4", label: "t", linked: true}
	maybeRename(nowhere, "t")
	nowhere.linked = false
	releaseLabel(nowhere)
	if got := renames(); got != "" {
		t.Errorf("no checkout, no folder to name it after: %q", got)
	}
}

func TestPaneCacheRunsOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "pane.log")
	bin := filepath.Join(dir, "herdr")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> " + log + "\n" +
		"if [ \"$1 $2\" = \"workspace list\" ]; then echo '{\"result\":{\"workspaces\":[{\"workspace_id\":\"w1\",\"label\":\"a\"},{\"workspace_id\":\"w2\",\"label\":\"b\"}]}}'; exit 0; fi\n" +
		"echo '{\"result\":{\"panes\":[{\"workspace_id\":\"w1\",\"cwd\":\"/tmp/one\"},{\"workspace_id\":\"w2\",\"cwd\":\"/tmp/two\"}]}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", bin)

	list, err := workspaceList()
	if err != nil {
		t.Fatal(err)
	}
	if got := firstPaneCwd(list, "w1"); got != "/tmp/one" {
		t.Fatalf("w1 cwd = %q", got)
	}
	if got := firstPaneCwd(list, "w2"); got != "/tmp/two" {
		t.Fatalf("w2 cwd = %q", got)
	}
	if got := firstPaneCwd(list, "missing"); got != "" {
		t.Fatalf("missing cwd = %q", got)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "pane list"); n != 1 {
		t.Errorf("pane list ran %d times, want 1:\n%s", n, data)
	}
}

// herdr refuses a report of more than 16 tokens: the set is split, every
// token goes out exactly once.
func TestReportCallsStayUnderTheLimit(t *testing.T) {
	seen := 0
	for _, args := range reportCalls("w1", map[string]string{"title": "x"}) {
		n := 0
		for _, a := range args {
			if a == "--token" || a == "--clear-token" {
				n++
			}
		}
		if n == 0 || n > reportMax {
			t.Errorf("a report of %d tokens", n)
		}
		seen += n
	}
	if seen != len(tokenNames) {
		t.Errorf("reported %d tokens, want %d", seen, len(tokenNames))
	}
}
