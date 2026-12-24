package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParsePending(t *testing.T) {
	cases := []struct {
		name, answer string
		want         []pendingItem
		ok           bool
	}{
		{"labels", "<pending>\n[pr] Mergear el PR 12.\n- [ci] Esperar CI\n2. Probar en staging\n[foo] Algo\n</pending>",
			[]pendingItem{{"pr", "Mergear el PR 12"}, {"ci", "Esperar CI"}, {"other", "Probar en staging"}, {"other", "Algo"}}, true},
		{"empty", "<pending/>", nil, true},
		{"empty pair", "<pending>\n</pending>", nil, true},
		{"the last tag wins", "<pending/> No, espera:\n<pending>\n[other] Probar\n</pending>", []pendingItem{{"other", "Probar"}}, true},
		{"no tag", "No queda nada pendiente.", nil, false},
		{"cut short", "<pending>\n[pr] Mergear", nil, false},
		{"an item that says nothing", "<pending>\n[other] Nada pendiente\n</pending>", nil, false},
		{"no answer", "", nil, false},
	}
	for _, c := range cases {
		if got, ok := parsePending(c.answer); ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v", c.name, got, ok)
		}
	}
}

func TestPendingFacts(t *testing.T) {
	merge, ci, deploy := pendingItem{"pr", "Mergear el PR"}, pendingItem{"ci", "Esperar CI"}, pendingItem{"other", "Desplegar"}
	other, ticket := pendingItem{"pr", "Mergear el PR 99"}, pendingItem{"ticket", "Cerrar el ticket"}
	pr := func(state, checks string, conflict bool) pendingPR { return pendingPR{12, state, checks, conflict} }
	cases := []struct {
		name  string
		facts pendingFacts
		items []pendingItem
		want  string
	}{
		{"nothing known", pendingFacts{}, []pendingItem{merge, deploy}, "falta: Mergear el PR (+1)"},
		{"nothing at all", pendingFacts{}, nil, textNothing},
		{"merged", pendingFacts{PR: pr("merged", "failure", true)}, []pendingItem{merge, ci, deploy}, "falta: Desplegar"},
		{"closed, only the PR was left", pendingFacts{PR: pr("closed", "", false)}, []pendingItem{merge}, textNothing},
		{"merged, but the item is about another PR", pendingFacts{PR: pr("merged", "", false)}, []pendingItem{other}, "falta: Mergear el PR 99"},
		{"failed CI first, said once", pendingFacts{PR: pr("open", "failure", false)}, []pendingItem{merge, ci}, "falta: arreglar CI en pr#12 (+1)"},
		{"conflicts", pendingFacts{PR: pr("draft", "", true)}, []pendingItem{deploy}, "falta: resolver conflictos en pr#12 (+1)"},
		{"an open PR is never nothing", pendingFacts{PR: pr("open", "success", false)}, nil, "falta: pr#12 sigue abierto"},
		{"another PR of the ticket", pendingFacts{PR: pr("merged", "", false), Others: []pendingPR{{34, "open", "", false}}}, []pendingItem{merge}, "falta: pr#34 sigue abierto"},
		{"another PR already named", pendingFacts{Others: []pendingPR{{99, "open", "", false}}}, []pendingItem{other}, "falta: Mergear el PR 99"},
		{"ticket done", pendingFacts{TicketDone: true}, []pendingItem{ticket, deploy}, "falta: Desplegar"},
	}
	for _, c := range cases {
		if got := pendingText(c.facts.apply(c.items)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	long := pendingText([]pendingItem{{"other", strings.Repeat("ñandú ", 30)}, deploy})
	if len([]rune(long)) > stopMax || !strings.HasSuffix(long, "… (+1)") {
		t.Errorf("a long item keeps the count: %q", long)
	}
}

func TestFactsOf(t *testing.T) {
	prs := emptySharedPRs()
	prs.Branches["me/a"] = map[string]sharedBranch{}
	for n, branch := range map[int]string{1: "ABC-1", 2: "claude/abc-1-more", 3: "claude/abc-1-old", 4: "ABC-12"} {
		u := fmt.Sprintf("https://github.com/me/a/pull/%d", n)
		state := "open"
		if n == 3 {
			state = "merged"
		}
		prs.Branches["me/a"][branch] = sharedBranch{URL: &u}
		prs.Pulls[u] = sharedPR{Number: n, State: state, Checks: "failure", Mergeable: "conflicting"}
	}
	w := &workspace{path: gitRepo(t, "me/a", "ABC-1"), ticket: "ABC-1", ticketState: "done", prURL: "https://github.com/me/a/pull/1"}
	want := pendingFacts{PR: pendingPR{1, "open", "failure", true}, Others: []pendingPR{{2, "open", "failure", true}}, TicketDone: true}
	if got := factsOf(w, prs); !reflect.DeepEqual(got, want) {
		t.Errorf("facts = %+v", got)
	}
}

// pendingSetup turns the list on in a scratch home whose default account has
// one transcript, and counts the drains the hook starts.
func pendingSetup(t *testing.T) (h *fakeHerdr, transcript string, drains *int) {
	t.Helper()
	h = fakeTurns(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	file := filepath.Join(home, "on")
	writeText(file, "on")
	t.Setenv("ASMETA_PENDING_FILE", file)
	t.Setenv("PATH", "/usr/bin:/bin") // no gh
	bin := filepath.Join(home, "herdr")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"result\":{\"workspaces\":[{\"workspace_id\":\"w1\",\"label\":\"one\"}]}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", bin)
	transcript = filepath.Join(home, ".claude", "projects", "x", "s1.jsonl")
	writeFileAtomic(transcript, []byte(chat("user", "Arregla el login")+chat("assistant", "Listo, falta probarlo.")))
	n := 0
	oldStart, oldAsk := startPendingDrain, askModelAs
	startPendingDrain = func() error { n++; return nil }
	t.Cleanup(func() { startPendingDrain, askModelAs = oldStart, oldAsk })
	return h, transcript, &n
}

func chat(who, text string) string {
	data, _ := json.Marshal(map[string]any{"type": who, "timestamp": "2026-01-01T00:00:00Z", "promptSource": "typed",
		"message": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
	return string(data) + "\n"
}

func TestPendingDrain(t *testing.T) {
	h, transcript, drains := pendingSetup(t)
	stop := fmt.Sprintf(`"transcript_path":%q,"last_assistant_message":"Listo, falta probarlo."`, transcript)
	answer, prompts := "<pending>\n[other] Probar el login\n[pr] Mergear\n</pending>", []string{}
	askModelAs = func(dir, prompt string) string {
		if dir != "" {
			t.Errorf("asked with %q", dir)
		}
		prompts = append(prompts, prompt)
		return answer
	}

	run1("Stop", stop)
	h.want(t, shown("w1", "stopped", textStopped))
	if *drains != 1 {
		t.Fatalf("a stop starts one drain, got %d", *drains)
	}
	runPendingDrain()
	h.want(t, shown("w1", "stopped", "falta: Probar el login (+1)"))
	if len(prompts) != 1 || strings.Count(prompts[0], "Listo, falta probarlo.") != 1 || !strings.Contains(prompts[0], "USUARIO: Arregla el login") {
		t.Errorf("prompts: %q", prompts)
	}
	if len(pendingQueued()) != 0 {
		t.Error("the queue is empty after a drain")
	}

	// The PR turned out to be red: the text follows without another call.
	writeJSONFile(pendingFactsFile("w1"), pendingFacts{PR: pendingPR{12, "open", "failure", false}})
	publishStop("w1", "")
	h.want(t, shown("w1", "stopped", "falta: arreglar CI en pr#12 (+2)"))
	os.Remove(pendingFactsFile("w1"))

	// The next stop does not show the list of this one, nor when it fails.
	run1("UserPromptSubmit", `"prompt_id":"p2"`)
	h.want(t, shown("w1", "working", textWorking))
	run1("Stop", stop+`,"prompt_id":"p2"`)
	h.want(t, shown("w1", "stopped", textStopped))
	answer = "No sé"
	runPendingDrain()
	h.want(t, shown("w1", "stopped", textStopped))

	// A stop the user already answered asks nothing.
	run1("UserPromptSubmit", `"prompt_id":"p3"`)
	run1("Stop", stop+`,"prompt_id":"p3"`)
	run1("UserPromptSubmit", `"prompt_id":"p4"`)
	h.calls = nil
	runPendingDrain()
	h.want(t)
	if len(prompts) != 2 {
		t.Errorf("%d model calls", len(prompts))
	}
}

func TestPendingNotQueued(t *testing.T) {
	_, transcript, drains := pendingSetup(t)
	path := fmt.Sprintf(`"transcript_path":%q`, transcript)
	run1("Stop", path+`,"last_assistant_message":"Push it?"`)
	run1("StopFailure", path+`,"prompt_id":"p2"`)
	run1("Stop", path+`,"prompt_id":"p3","background_tasks":[`+sleepTask+`]`)
	if *drains != 0 {
		t.Errorf("a question, a failure and a wait have no list: %d drains", *drains)
	}
	writeText(os.Getenv("ASMETA_PENDING_FILE"), "off")
	run1("Stop", path+`,"prompt_id":"p4"`)
	if *drains != 0 || len(pendingQueued()) != 0 {
		t.Error("off means off")
	}
}

// Another account's transcript never reaches the model.
func TestPendingOwnAccount(t *testing.T) {
	h, _, _ := pendingSetup(t)
	askModelAs = func(string, string) string { t.Error("asked"); return "<pending/>" }
	home := os.Getenv("HOME")
	foreign := filepath.Join(home, ".claude-work", "projects", "x", "s1.jsonl")
	writeFileAtomic(foreign, []byte(chat("assistant", "Listo.")))
	run1("Stop", fmt.Sprintf(`"transcript_path":%q`, foreign))
	runPendingDrain()
	h.want(t, shown("w1", "stopped", textStopped), shown("w1", "stopped", textStopped))
	if !ownTranscript(foreign, filepath.Join(home, ".claude-work")) {
		t.Error("its own account may read it")
	}
	env := accountEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=x", "CLAUDE_CODE_OAUTH_TOKEN=x", "CLAUDE_CONFIG_DIR=/a"}, "/b")
	if !slices.Equal(env, []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/b"}) {
		t.Errorf("env = %v", env)
	}
}

func TestPendingUrgency(t *testing.T) {
	h, _, _ := pendingSetup(t)
	h.agents = `{"agent":"claude","pane_id":"w1:p1"},{"agent":"claude","pane_id":"w1:p2"}`
	set := func(pane, session string, age time.Duration, items []pendingItem) {
		at := time.Now().Add(-age).UnixNano()
		writeJSONFile(turnFile(pane), turnState{Kind: turnStopped, Text: textStopped, Session: session, At: at})
		if items != nil {
			writeJSONFile(pendingFile(session), pendingList{At: at, Items: items})
		}
	}
	set("w1:p1", "s1", time.Hour, []pendingItem{{"other", "Probar"}})
	set("w1:p2", "s2", time.Minute, []pendingItem{})
	publishStop("w1", "")
	h.want(t, shown("w1", "stopped", "falta: Probar"))
	set("w1:p1", "s3", time.Hour, nil)
	publishStop("w1", "")
	h.want(t, shown("w1", "stopped", textStopped)) // one unknown: not "nothing"
	set("w1:p1", "s4", time.Hour, []pendingItem{})
	publishStop("w1", "")
	h.want(t, shown("w1", "stopped", textNothing))
}

func TestRepublishPending(t *testing.T) {
	h, _, _ := pendingSetup(t)
	at := time.Now().UnixNano()
	writeJSONFile(turnFile("w1:p1"), turnState{Kind: turnStopped, Text: textStopped, Session: "s1", At: at})
	writeJSONFile(pendingFile("s1"), pendingList{At: at, Items: []pendingItem{{"pr", "Mergear el PR"}}})
	h.agents = `{"agent":"claude","pane_id":"w1:p1"}`
	u := "https://github.com/me/a/pull/1"
	prs := emptySharedPRs()
	w := &workspace{id: "w1", path: "/x", prURL: u}
	for _, c := range []struct{ state, want string }{{"open", "falta: Mergear el PR"}, {"merged", textNothing}} {
		prs.Pulls[u] = sharedPR{Number: 1, State: c.state}
		republishPending(w, prs)
		h.want(t, shown("w1", "stopped", c.want))
		republishPending(w, prs)
		h.want(t) // nothing new to say
	}
}

func TestConversation(t *testing.T) {
	data := chat("user", "Hola") +
		`{"type":"user","isMeta":true,"message":{"content":"meta"}}` + "\n" +
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"side"}]}}` + "\n" +
		`{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"limit"}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"secret output"}]}}` + "\n" +
		`{"type":"user","message":{"content":"<command-name>/myship</command-name><command-args>now</command-args>"}}` + "\n" +
		"not json \"message\"\n" + chat("assistant", "Listo")
	msgs := parseConversation([]byte(data))
	if got := conversationTail(msgs); got != "USUARIO: Hola\n\nUSUARIO: /myship now\n\nAGENTE: Listo" {
		t.Errorf("conversation: %q", got)
	}
	if got := withLast(msgs, "Listo"); len(got) != 3 {
		t.Error("a message already there is not repeated")
	}
	if got := withLast(msgs, "Otro"); len(got) != 4 || got[3].text != "Otro" {
		t.Error("a message the transcript lacks is added")
	}
	long := conversationTail([]chatMsg{{user: true, text: strings.Repeat("a", 50000)}, {text: strings.Repeat("b", 50000) + "FIN"}})
	if n := len([]rune(long)); n > pendingChars+200 || !strings.HasSuffix(long, "FIN") {
		t.Errorf("%d characters", n)
	}
}

func TestPendingEval(t *testing.T) {
	for q, want := range map[string]bool{
		"que falta hacer aca?": true, "¿Qué falta hacer aquí?": true, "ok falta algo que hacer?": true, "queda algo por hacer": true,
		"ya lo mergee, que sigue?": false, "que falta para mergear esto?": false, "haz lo que falta": false,
	} {
		if got := rePendingQuestion.MatchString(plainPrompt(q)); got != want {
			t.Errorf("%q = %v", q, got)
		}
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	session := func(account, name, last, answer string) {
		writeFileAtomic(filepath.Join(home, account, "projects", "x", name+".jsonl"), []byte(
			strings.ReplaceAll(chat("user", "Haz X")+chat("assistant", last)+chat("user", "que falta hacer aca?")+chat("assistant", answer)+chat("user", "gracias"),
				"2026-01-01", "2026-01-0"+name)))
	}
	session(".claude", "1", "Hecho 1", "Falta probar")
	session(".claude-syft", "2", "Hecho 2", "No queda nada")
	session(".claude-syft", "3", "Hecho 3", "Falta mergear")
	session(".claude", "4", "¿Hago push?", "Falta el push") // ended in a question
	old := askModelAs
	t.Cleanup(func() { askModelAs = old })
	askModelAs = func(dir, prompt string) string {
		if want := strings.Contains(prompt, "Hecho 1") || strings.Contains(prompt, "Falta probar"); want != (dir == "") {
			t.Errorf("account %q for %q", dir, prompt[len(prompt)-60:])
		}
		switch {
		case strings.Contains(prompt, "Hecho 1"):
			return "<pending>\n[other] Probar\n</pending>"
		case strings.Contains(prompt, "Hecho"):
			return "<pending/>"
		case strings.Contains(prompt, "Falta probar"):
			return "<real>Probar</real>\n<match>first</match>"
		case strings.Contains(prompt, "No queda nada"):
			return "<real>nada</real>\n<match>no</match>"
		}
		return "<real>Mergear</real>\n<match>no</match>"
	}
	var out bytes.Buffer
	if code := runPendingEval(nil, &out); code != 0 {
		t.Fatal(code)
	}
	for _, want := range []string{"**below the bar**", "First-item hits: 2 of 3 (67%)", "nothing is pending: 2, false: 1", "Model calls: 6", "Mergear | FALSE NOTHING"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if !evalPasses(40, 0, 50) || evalPasses(39, 0, 50) || evalPasses(50, 1, 50) || evalPasses(0, 0, 0) {
		t.Error("the bar is 80% and no false nothing")
	}
}
