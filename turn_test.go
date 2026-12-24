package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

var turnT0 = time.Unix(1_800_000_000, 0)

// hook decodes a payload as a hook gets it (fields as Claude Code 2.1.358
// sends them), for session s1 and turn p1 unless it says otherwise.
func hook(t *testing.T, event, fields string) hookPayload {
	t.Helper()
	p := hookPayload{Event: event, SessionID: "s1", PromptID: "p1"}
	if fields != "" {
		if err := json.Unmarshal([]byte("{"+fields+"}"), &p); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

const (
	askInput  = `"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Which database?"}]}`
	bashInput = `"tool_name":"Bash","tool_input":{"command":"sleep 30","description":"Slow write"}`
	otherBash = `"tool_name":"Bash","tool_input":{"command":"ls"}`
	sleepTask = `{"type":"shell","status":"running","description":"Wait for the deploy","command":"sleep 20"}`
	httpTask  = `{"type":"shell","status":"running","description":"Serve files","command":"python3 -m http.server 80"}`
	doneTask  = `{"type":"shell","status":"completed","description":"Old","command":"sleep 1"}`
)

func TestTurnMapping(t *testing.T) {
	cases := []struct{ name, event, fields, kind, text string }{
		{"prompt", "UserPromptSubmit", ``, "working", "trabajando"},
		{"tool", "PreToolUse", bashInput, "working", "trabajando"},
		{"tool failed", "PostToolUseFailure", bashInput, "working", "trabajando"},
		{"question tool", "PreToolUse", askInput, "user", "te espera: Which database?"},
		{"plan", "PreToolUse", `"tool_name":"ExitPlanMode","tool_input":{"plan":"# x"}`, "user", "te espera: aprobar el plan"},
		{"permission", "PermissionRequest", bashInput, "user", "te espera: permiso: Slow write"},
		{"permission on a file", "PermissionRequest", `"tool_name":"Write","tool_input":{"file_path":"/a/b.go","content":"x"}`, "user", "te espera: permiso: Write b.go"},
		{"permission notice", "Notification", `"notification_type":"permission_prompt"`, "user", "te espera: permiso"},
		{"stop", "Stop", `"last_assistant_message":"Done."`, "stopped", "paró: sin revisar"},
		{"stop with a question", "Stop", `"last_assistant_message":"Ready.\n\nShould I push it?"`, "user", "te espera: Should I push it?"},
		{"background task", "Stop", `"last_assistant_message":"Started.","background_tasks":[` + doneTask + `,` + sleepTask + `]`, "waiting", "espera: Wait for the deploy"},
		{"question beats waiting", "Stop", `"last_assistant_message":"Push?","background_tasks":[` + sleepTask + `]`, "user", "te espera: Push?"},
		{"dev server", "Stop", `"last_assistant_message":"Up.","background_tasks":[` + httpTask + `]`, "stopped", "paró: sin revisar"},
		{"finished task", "Stop", `"background_tasks":[` + doneTask + `]`, "stopped", "paró: sin revisar"},
		{"subagent", "Stop", `"background_tasks":[{"type":"subagent","status":"running","description":"Look around"}]`, "waiting", "espera: Look around"},
		{"cron", "Stop", `"background_tasks":[` + httpTask + `],"session_crons":[{"prompt":"check CI"}]`, "waiting", "espera: cron check CI"},
		{"api error", "StopFailure", `"last_assistant_message":"API Error?"`, "failed", "se cortó"},
	}
	for _, c := range cases {
		got, changed := turnState{}.next(hook(t, c.event, c.fields), turnT0)
		if !changed || got.Kind != c.kind || got.Text != c.text {
			t.Errorf("%s: %v %q %q, want %q %q", c.name, changed, got.Kind, got.Text, c.kind, c.text)
		}
	}
	for _, event := range []string{"SessionStart", "SubagentStop", "Notification"} {
		if _, changed := (turnState{}).next(hook(t, event, ``), turnT0); changed {
			t.Errorf("%s says nothing", event)
		}
	}
}

// step is an event some time after the first; a status is herdr's, applied to
// a settled state as runStatus does.
type step struct {
	after         time.Duration
	event, fields string
	want          string // kind after it
}

func TestTurnOrder(t *testing.T) {
	const ms = time.Millisecond
	cases := map[string][]step{
		"a permission approved, then its long tool ends": {
			{0, "PreToolUse", bashInput, "working"},
			{10 * ms, "PermissionRequest", bashInput, "user"},
			{20 * ms, "status", "blocked", "user"},
			{8 * time.Second, "status", "working", "working"},
			{38 * time.Second, "PostToolUse", bashInput, "working"},
		},
		"PreToolUse arrives after its PermissionRequest": {
			{0, "PermissionRequest", bashInput, "user"},
			{5 * ms, "PreToolUse", bashInput, "user"},
			{5 * time.Second, "PreToolUse", bashInput, "user"},
			{6 * time.Second, "PostToolUse", otherBash, "user"}, // a parallel tool
			{7 * time.Second, "PostToolUse", bashInput, "working"},
		},
		"a second permission, then both dismissed": {
			{0, "PermissionRequest", bashInput, "user"},
			{10 * ms, "PermissionRequest", otherBash, "user"},
			{5 * time.Second, "status", "idle", "stopped"},
		},
		"a question answered": {
			{0, "PreToolUse", askInput, "user"},
			{1 * ms, "PermissionRequest", askInput, "user"},
			{6 * time.Second, "Notification", `"notification_type":"permission_prompt"`, "user"},
			{7 * time.Second, "PostToolUse", `"tool_name":"AskUserQuestion","tool_input":{"answers":{}}`, "working"},
		},
		"hooks that arrive after the Stop": {
			{0, "UserPromptSubmit", ``, "working"},
			{5 * time.Second, "Stop", ``, "stopped"},
			{5*time.Second + 5*ms, "PostToolUse", bashInput, "stopped"},
			{5*time.Second + 6*ms, "PreToolUse", bashInput, "stopped"},
			{5*time.Second + 7*ms, "PermissionRequest", bashInput, "stopped"},
			{5*time.Second + 8*ms, "UserPromptSubmit", ``, "stopped"},
			{9 * time.Second, "PreToolUse", bashInput, "working"}, // a Stop hook made it go on
		},
		"a permission notice that arrives after a failure": {
			{0, "StopFailure", ``, "failed"},
			{5 * ms, "Notification", `"notification_type":"permission_prompt"`, "failed"},
		},
		"a Stop hook makes it go on after a question": {
			{0, "Stop", `"last_assistant_message":"Push?"`, "user"},
			{5 * ms, "PostToolUse", bashInput, "user"}, // late
			{3 * time.Second, "PreToolUse", bashInput, "working"},
		},
		"the next prompt right after a Stop": {
			{0, "Stop", ``, "stopped"},
			{5 * ms, "UserPromptSubmit", `"prompt_id":"p2"`, "working"},
			{10 * ms, "Stop", ``, "working"}, // the last turn's, late
			{9 * time.Second, "Stop", `"prompt_id":"p2"`, "stopped"},
		},
		"another session took the pane": {
			{0, "PreToolUse", askInput, "user"},
			{5 * ms, "PreToolUse", `"session_id":"s2",` + bashInput, "working"},
			{9 * ms, "Stop", ``, "working"}, // the old session's, late
			{9 * ms, "SessionEnd", ``, "working"},
		},
		"hooks that arrive after SessionEnd": {
			{0, "UserPromptSubmit", ``, "working"},
			{time.Minute, "SessionEnd", ``, ""},
			{time.Minute + 5*ms, "Stop", ``, ""},
			{time.Hour, "UserPromptSubmit", `"prompt_id":"p2"`, "working"}, // resumed
		},
		"herdr's status does not touch what a Stop said": {
			{0, "Stop", `"last_assistant_message":"Push?"`, "user"},
			{5 * time.Second, "status", "working", "user"},
			{6 * time.Second, "status", "idle", "user"},
		},
		"an idle notice of a turn with no Stop": {
			{0, "UserPromptSubmit", ``, "working"},
			{time.Minute, "Notification", `"notification_type":"idle_prompt"`, "stopped"},
		},
	}
	for name, steps := range cases {
		var s turnState
		for i, st := range steps {
			now := turnT0.Add(st.after)
			if st.event == "status" {
				s, _ = s.withStatus(st.fields, now)
			} else {
				s, _ = s.next(hook(t, st.event, st.fields), now)
			}
			if s.Kind != st.want {
				t.Errorf("%s, step %d (%s): %q, want %q", name, i, st.event, s.Kind, st.want)
			}
		}
	}
}

func TestClosingQuestion(t *testing.T) {
	cases := map[string]string{
		"All good. ¿Hago push a `main`?":              "¿Hago push a main?",
		"I am done. Two options! Should I **push**?":  "Should I push?",
		"- **Merge it?**":                             "Merge it?",
		"Run this?\n```sh\nrm x\n```\n":               "Run this?",
		"Done.\n```\nready?\n```":                     "",
		"What next?\n\nI would start with the tests.": "",
		"See https://x.dev/a?":                        "",
		"The operator is `a?`":                        "",
		"The operator is `a?":                         "",
		"":                                            "",
		"> Should I deploy?":                          "",
		"www.x.dev/a?":                                "",
		"?":                                           "?",
	}
	for in, want := range cases {
		if got := closingQuestion(in); got != want {
			t.Errorf("closingQuestion(%q) = %q, want %q", in, got, want)
		}
	}
	long := stopText("te espera: ", strings.Repeat("ñandú ", 40))
	if n := len([]rune(long)); n > stopMax || !strings.HasSuffix(long, "…") {
		t.Errorf("a long text is cut: %d %q", n, long)
	}
}

func TestNeverEnds(t *testing.T) {
	for command, want := range map[string]bool{
		"npm run dev": true, "pnpm dev:web": true, "npm start": true, "vitest --watch": true, "PORT=1 pnpm --filter web dev": true,
		"cd web && npm run dev": true, "npm run dev && gh run watch 123": true, "hugo serve": true,
		"docker compose -f x.yml up": true, "kubectl port-forward svc/a 80": true, "tail -n 5 -f log": true,
		"python3 -m http.server 80": true,
		"sleep 20":                  false, "go test ./... > /dev/null 2>&1": false, "./start-job.sh": false,
		"gh run watch 123": false, "gh pr checks 5 --watch": false, "docker compose up -d": false,
		"kubectl rollout status deploy/web -n dev": false, "./deploy.sh --env dev": false,
		"echo start && sleep 120": false, "git checkout dev && make build": false, "": false,
	} {
		if got := neverEnds(command); got != want {
			t.Errorf("neverEnds(%q) = %v", command, got)
		}
	}
}

// fakeHerdr answers the turn entries' herdr calls and records them.
type fakeHerdr struct {
	calls  []string
	agents string // the agents of `agent list`
	pane   string // what `pane get` says the pane's id is
	status string // and its status
	down   bool   // reports fail
}

// fakeTurns points the turn state at a scratch dir and herdr at a fake.
func fakeTurns(t *testing.T) *fakeHerdr {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HERDR_PLUGIN_STATE_DIR", dir)
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	h := &fakeHerdr{pane: "w1:p1"}
	oldDir, oldHerdr, oldSleep := stateDir, turnHerdr, turnSleep
	stateDir = dir
	turnHerdr = func(_ time.Duration, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		switch {
		case call == "agent list":
			return []byte(`{"result":{"agents":[` + h.agents + `]}}`), nil
		case strings.HasPrefix(call, "pane get"):
			return []byte(`{"result":{"pane":{"pane_id":"` + h.pane + `","agent_status":"` + h.status + `"}}}`), nil
		case h.down:
			return nil, errors.New("down")
		}
		i := strings.Index(call, "--seq ")
		_, rest, _ := strings.Cut(call[i+6:], " ")
		h.calls = append(h.calls, call[:i]+rest)
		return nil, nil
	}
	turnSleep = func(time.Duration) { t.Error("unexpected wait") }
	t.Cleanup(func() { stateDir, turnHerdr, turnSleep = oldDir, oldHerdr, oldSleep })
	return h
}

func (h *fakeHerdr) want(t *testing.T, calls ...string) {
	t.Helper()
	if got := strings.Join(h.calls, "\n"); got != strings.Join(calls, "\n") {
		t.Errorf("reports:\n%s\nwant:\n%s", got, strings.Join(calls, "\n"))
	}
	h.calls = nil
}

func shown(ws, kind, text string) string {
	return "workspace report-metadata " + ws + " --source asmeta-turn --token stop=" + text + " --token stop_kind=" + kind
}

func cleared(ws string) string {
	return "workspace report-metadata " + ws + " --source asmeta-turn --clear-token stop --clear-token stop_kind"
}

func payload(event, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return fmt.Sprintf(`{"hook_event_name":%q,"session_id":"s1","prompt_id":"p1"%s}`, event, fields)
}

func run1(event, fields string) int { return runHook(strings.NewReader(payload(event, fields))) }

func TestRunHook(t *testing.T) {
	h := fakeTurns(t)
	run1("UserPromptSubmit", "")
	run1("PreToolUse", bashInput) // no change: no report
	h.want(t, shown("w1", "working", "trabajando"))
	run1("SessionEnd", `"reason":"other"`)
	run1("Stop", "") // late
	h.want(t, cleared("w1"))
}

func TestRunHookIgnores(t *testing.T) {
	h := fakeTurns(t)
	ignored := func(name string) {
		if run1("Stop", "") != 0 || len(turnPanes("")) != 0 {
			t.Errorf("%s must exit 0 and leave no state", name)
		}
	}
	for _, entry := range []string{"sdk-cli", "sdk-ts"} {
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", entry)
		ignored(entry)
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("HERDR_PANE_ID", "")
	ignored("no pane")
	t.Setenv("HERDR_PANE_ID", "../../x:p1")
	ignored("a pane id that is a path")
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("HERDR_ENV", "")
	ignored("outside herdr")
	t.Setenv("HERDR_ENV", "1")
	if run1("PreToolUse", `"agent_id":"a1",`+bashInput) != 0 || runHook(strings.NewReader("{")) != 0 || len(turnPanes("")) != 0 {
		t.Error("a subagent's event and a broken payload leave no state")
	}
	h.want(t)
	if run1("Stop", "") != 0 || len(turnPanes("")) != 1 {
		t.Error("the same event of the pane's own agent is kept")
	}
}

func TestFailedReportIsRetried(t *testing.T) {
	h := fakeTurns(t)
	h.down = true
	run1("UserPromptSubmit", "")
	h.down = false
	run1("PreToolUse", bashInput) // changes nothing, but the sidebar is behind
	run1("PreToolUse", bashInput)
	h.want(t, shown("w1", "working", "trabajando"))
}

func TestMovedPane(t *testing.T) {
	h := fakeTurns(t)
	run1("UserPromptSubmit", "")
	h.pane = "w5:p9"
	run1("Stop", "")
	h.want(t, shown("w1", "working", "trabajando"), cleared("w1"), shown("w5", "stopped", textStopped))
	if got := turnPanes(""); len(got) != 1 || got[0] != "w5:p9" {
		t.Errorf("the state follows the pane: %v", got)
	}
}

func TestMostUrgentPane(t *testing.T) {
	// p2 asks; p3 and p4 say they failed, but herdr lists no Claude there.
	h := fakeTurns(t)
	h.agents = `{"agent":"claude","pane_id":"w1:p2"},{"agent":"codex","pane_id":"w1:p4"}`
	writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnUser, Text: "te espera: Push?", Session: "s2", At: 1})
	writeJSONFile(turnFile("w1:p3"), turnState{Kind: turnFailed, Text: textFailed, Session: "s3", At: 2})
	writeJSONFile(turnFile("w1:p4"), turnState{Kind: turnFailed, Text: textFailed, Session: "s4", At: 2})
	writeJSONFile(turnFile("w10:p1"), turnState{Kind: turnUser, Text: "te espera: other", Session: "s5", At: 3})
	run1("UserPromptSubmit", "")
	h.want(t, shown("w1", "user", "te espera: Push?"))
	os.Remove(turnFile("w1:p2"))
	run1("Stop", "")
	h.want(t, shown("w1", "stopped", textStopped))
	writeJSONFile(turnFile("w1:p3"), turnState{Kind: turnFailed, Text: textFailed, Session: "s3", At: time.Now().UnixNano()})
	publishStop("w1", "w1:p1")
	h.want(t, shown("w1", "failed", textFailed)) // too new for herdr to list
}

// TestConcurrentHooks runs many hooks of two panes at once: no event is lost
// and no lock is left behind.
func TestConcurrentHooks(t *testing.T) {
	fakeTurns(t)
	turnHerdr = func(time.Duration, ...string) ([]byte, error) { return nil, errors.New("down") }
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pane := fmt.Sprintf("w1:p%d", i%2)
			updateTurn(pane, func(s turnState) (turnState, turnChange) {
				s.At++
				return s, turnSave
			})
		}()
	}
	wg.Wait()
	if a, b := readTurn("w1:p0").At, readTurn("w1:p1").At; a != 20 || b != 20 {
		t.Errorf("updates kept: %d and %d of 20", a, b)
	}
}

func TestRunStatus(t *testing.T) {
	h := fakeTurns(t)
	h.agents = `{"agent":"claude","pane_id":"w1:p1"}`
	event := func(pane, status string) {
		t.Setenv("HERDR_PLUGIN_EVENT_JSON", `{"event":"pane_agent_status_changed","data":{"pane_id":"`+pane+`","agent_status":"`+status+`"}}`)
		if runStatus() != 0 {
			t.Error("exit")
		}
	}
	set := func(kind string, dialog bool, age time.Duration) {
		writeJSONFile(turnFile("w1:p1"), turnState{Kind: kind, Text: kind, Dialog: dialog, At: time.Now().Add(-age).UnixNano()})
	}
	set(turnUser, true, time.Minute)
	h.status = "blocked"
	event("w1:p9", "working") // a pane with no hooks
	event("w1:p1", "idle")    // herdr says blocked by now: old news
	event("w1:p1", "blocked")
	h.want(t)
	h.status = "working"
	event("w1:p1", "working")
	h.want(t, shown("w1", "working", "trabajando"))

	// Esc a moment after the prompt: the event comes once, too early.
	waits := 0
	settle := func(kind string, dialog bool) {
		turnSleep = func(d time.Duration) {
			if waits++; d <= 0 || d > turnGrace {
				t.Errorf("wait of %s", d)
			}
			set(kind, dialog, turnGrace) // time passes
		}
	}
	set(turnWorking, false, 100*time.Millisecond)
	settle(turnWorking, false)
	h.status = "done"
	event("w1:p1", "done")
	h.want(t, shown("w1", "stopped", textStopped))
	// A permission approved at once.
	set(turnUser, true, 100*time.Millisecond)
	settle(turnUser, true)
	h.status = "working"
	event("w1:p1", "working")
	h.want(t, shown("w1", "working", "trabajando"))
	// herdr's done beats the Stop hook: the Stop has the last word.
	set(turnWorking, false, 100*time.Millisecond)
	settle(turnWaiting, false)
	h.status = "done"
	event("w1:p1", "done")
	h.want(t)
	if waits != 3 || readTurn("w1:p1").Kind != turnWaiting {
		t.Errorf("waits %d, %+v", waits, readTurn("w1:p1"))
	}
}

func TestRefreshStops(t *testing.T) {
	h := fakeTurns(t)
	oldPanes, oldRead, oldAt := agentPanes, liveAgentsRead, agentsReadAt
	t.Cleanup(func() { agentPanes, liveAgentsRead, agentsReadAt = oldPanes, oldRead, oldAt })
	liveAgentsRead = true
	h.agents = `{"agent":"claude","pane_id":"w1:p2"}`
	list := wsList{}
	list.Result.Workspaces = []wsEntry{{ID: "w1"}, {ID: "w2"}}
	fill := func() {
		agentPanes, agentsReadAt = map[string]string{"w1:p2": "idle"}, time.Now()
		old := time.Now().Add(-time.Minute).UnixNano()
		writeJSONFile(turnFile("w1:p1"), turnState{Kind: turnUser, Text: "te espera: x", At: old}) // killed
		writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // interrupted
		writeJSONFile(turnFile("w9:p1"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // closed space
	}

	fill()
	refreshStops(list, []string{"w1", "w2", ""}, true)
	h.want(t, shown("w1", "stopped", textStopped)) // w2 has nothing to say
	if got := turnPanes(""); len(got) != 2 || !unpublished("w1") {
		t.Errorf("startup keeps the files of a space that exists: %v", got)
	}
	fill()
	refreshStops(list, []string{"w1", "w2"}, false)
	h.want(t, shown("w1", "stopped", textStopped))
	if got := turnPanes(""); len(got) != 1 || got[0] != "w1:p2" || unpublished("w1") {
		t.Errorf("files left: %v", got)
	}

	// A prompt sent after herdr's list was read is not undone by it.
	fill()
	writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnWorking, Text: textWorking, At: time.Now().UnixNano()})
	refreshStops(list, []string{"w1"}, false)
	h.want(t, shown("w1", "working", textWorking))

	fill()
	agentPanes = nil // herdr did not answer: nothing is dropped
	refreshStops(list, []string{"w1"}, false)
	if len(turnPanes("w1")) != 2 {
		t.Errorf("herdr unreadable: %v", turnPanes("w1"))
	}
}
