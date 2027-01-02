package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
		{"prompt", "UserPromptSubmit", ``, "working", "working"},
		{"tool", "PreToolUse", bashInput, "working", "working"},
		{"tool failed", "PostToolUseFailure", bashInput, "working", "working"},
		{"question tool", "PreToolUse", askInput, "user", "needs you: Which database?"},
		{"plan", "PreToolUse", `"tool_name":"ExitPlanMode","tool_input":{"plan":"# x"}`, "user", "needs you: approve the plan"},
		{"permission", "PermissionRequest", bashInput, "user", "needs you: permission: Slow write"},
		{"permission on a file", "PermissionRequest", `"tool_name":"Write","tool_input":{"file_path":"/a/b.go","content":"x"}`, "user", "needs you: permission: Write b.go"},
		{"permission notice", "Notification", `"notification_type":"permission_prompt"`, "user", "needs you: permission"},
		{"stop", "Stop", `"last_assistant_message":"Done."`, "stopped", "stopped: not checked"},
		{"stop with a question", "Stop", `"last_assistant_message":"Ready.\n\nShould I push it?"`, "user", "needs you: Should I push it?"},
		{"background task", "Stop", `"last_assistant_message":"Started.","background_tasks":[` + doneTask + `,` + sleepTask + `]`, "waiting", "waiting: Wait for the deploy"},
		{"question beats waiting", "Stop", `"last_assistant_message":"Push?","background_tasks":[` + sleepTask + `]`, "user", "needs you: Push?"},
		{"dev server", "Stop", `"last_assistant_message":"Up.","background_tasks":[` + httpTask + `]`, "stopped", "stopped: not checked"},
		{"finished task", "Stop", `"background_tasks":[` + doneTask + `]`, "stopped", "stopped: not checked"},
		{"subagent", "Stop", `"background_tasks":[{"type":"subagent","status":"running","description":"Look around"}]`, "waiting", "waiting: Look around"},
		{"cron", "Stop", `"background_tasks":[` + httpTask + `],"session_crons":[{"prompt":"check CI"}]`, "waiting", "waiting: cron check CI"},
		{"api error", "StopFailure", `"last_assistant_message":"API Error?"`, "failed", "cut off"},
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
			{20 * ms, "status", "blocked", "user"},
			{30 * ms, "PermissionRequest", otherBash, "user"}, // herdr says nothing new
			{5 * time.Second, "status", "idle", "stopped"},
		},
		"herdr sees the dialog before its hook is handled": {
			{0, "UserPromptSubmit", ``, "working"},
			{5 * time.Second, "blocked", ``, "working"},
			{5*time.Second + 5*ms, "PermissionRequest", bashInput, "user"},
			{9 * time.Second, "status", "idle", "stopped"},
		},
		"herdr does not recognize the dialog": {
			{0, "PermissionRequest", bashInput, "user"},
			{5 * time.Second, "status", "idle", "user"},
		},
		"a dialog that fires no hook": {
			{0, "PreToolUse", bashInput, "working"},
			{5 * time.Second, "status", "blocked", "user"},
			{9 * time.Second, "status", "working", "working"},
		},
		"a stop guessed from herdr, then the real one": {
			{0, "UserPromptSubmit", ``, "working"},
			{time.Minute, "status", "idle", "stopped"},
			{time.Minute + 5*ms, "Stop", ``, "stopped"},
			{time.Minute + 9*ms, "PostToolUse", bashInput, "stopped"}, // late
		},
		"the prompt arrives after its own dialog": {
			{0, "PreToolUse", askInput, "user"},
			{5 * ms, "UserPromptSubmit", ``, "user"},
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
			if st.event == "blocked" { // only noted, not acted on yet
				s, _ = s.withBlocked(true)
			} else if st.event == "status" {
				s, _ = s.withBlocked(st.fields == "blocked")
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
	long := stopText("needs you: ", strings.Repeat("ñandú ", 40))
	if n := len([]rune(long)); n > stopMax || !strings.HasSuffix(long, "…") {
		t.Errorf("a long text is cut: %d %q", n, long)
	}
}

func TestNeverEnds(t *testing.T) {
	for command, want := range map[string]bool{
		"npm run dev": true, "pnpm dev:web": true, "npm start": true, "vitest --watch": true, "PORT=1 pnpm --filter web dev": true,
		"cd web && npm run dev": true, "npm run dev && gh run watch 123": true, "hugo serve": true,
		"docker compose -f x.yml up": true, "kubectl port-forward svc/a 80": true, "tail -n 5 -f log": true,
		"python3 -m http.server 80": true, "nohup npm run dev": true, "env PORT=3 npm run dev": true, "(npm run dev)": true,
		"bash -c 'npm run dev'": true, "zsh -lc \"cd web && npm start\"": true, "npm --silent start": true, "nohup sleep 20": false,
		"bash -c 'sleep 20'": false, "npm run build --env dev": false, "make -C dev build": false, "env": false,
		"sleep 20": false, "go test ./... > /dev/null 2>&1": false, "./start-job.sh": false,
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
	gets   int    // calls to `pane get`
	lost   int    // how many of them fail first
	clock  time.Duration
	during func() // runs once, in the first wait
}

// fakeTurns points the turn state at a scratch dir and herdr at a fake.
func fakeTurns(t *testing.T) *fakeHerdr {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HERDR_PLUGIN_STATE_DIR", dir)
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("ASMETA_PENDING_FILE", filepath.Join(dir, "none")) // not the user's
	h := &fakeHerdr{pane: "w1:p1"}
	oldDir, oldHerdr, oldSleep, oldNow := stateDir, turnHerdr, turnSleep, turnNow
	stateDir = dir
	turnHerdr = func(_ time.Duration, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		switch {
		case call == "agent list":
			return []byte(`{"result":{"agents":[` + h.agents + `]}}`), nil
		case strings.HasPrefix(call, "pane get"):
			if h.gets++; h.gets <= h.lost {
				return nil, errors.New("timeout")
			}
			return []byte(`{"result":{"pane":{"pane_id":"` + h.pane + `","agent_status":"` + h.status + `"}}}`), nil
		case h.down:
			return nil, errors.New("down")
		}
		i := strings.Index(call, "--seq ")
		_, rest, _ := strings.Cut(call[i+6:], " ")
		h.calls = append(h.calls, call[:i]+rest)
		return nil, nil
	}
	turnNow = func() time.Time { return time.Now().Add(h.clock) }
	turnSleep = func(d time.Duration) {
		if f := h.during; f != nil {
			h.during = nil
			f()
		}
		h.clock += d
	}
	t.Cleanup(func() { stateDir, turnHerdr, turnSleep, turnNow = oldDir, oldHerdr, oldSleep, oldNow })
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
	h.want(t, shown("w1", "working", "working"))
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
	h.want(t, shown("w1", "working", "working"))
}

func TestMovedPane(t *testing.T) {
	h := fakeTurns(t)
	run1("UserPromptSubmit", "")
	h.pane = "w5:p9"
	run1("Stop", "")
	h.want(t, shown("w1", "working", "working"), cleared("w1"), shown("w5", "stopped", textStopped))
	if got := turnPanes(""); len(got) != 1 || got[0] != "w5:p9" {
		t.Errorf("the state follows the pane: %v", got)
	}
}

func TestMostUrgentPane(t *testing.T) {
	// p2 asks; p3 and p4 say they failed, but herdr lists no Claude there.
	h := fakeTurns(t)
	h.agents = `{"agent":"claude","pane_id":"w1:p2"},{"agent":"codex","pane_id":"w1:p4"}`
	writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnUser, Text: "needs you: Push?", Session: "s2", At: 1})
	writeJSONFile(turnFile("w1:p3"), turnState{Kind: turnFailed, Text: textFailed, Session: "s3", At: 2})
	writeJSONFile(turnFile("w1:p4"), turnState{Kind: turnFailed, Text: textFailed, Session: "s4", At: 2})
	writeJSONFile(turnFile("w10:p1"), turnState{Kind: turnUser, Text: "needs you: other", Session: "s5", At: 3})
	run1("UserPromptSubmit", "")
	h.want(t, shown("w1", "user", "needs you: Push?"))
	os.Remove(turnFile("w1:p2"))
	run1("Stop", "")
	h.want(t, shown("w1", "stopped", textStopped))
	writeJSONFile(turnFile("w1:p3"), turnState{Kind: turnFailed, Text: textFailed, Session: "s3", At: time.Now().UnixNano()})
	publishStop("w1", "w1:p1")
	h.want(t, shown("w1", "failed", textFailed)) // too new for herdr to list
}

// TestConcurrentHooks runs the hooks of several panes of a workspace at once,
// as separate processes would: the report herdr keeps, the one with the
// highest sequence number, says what the files say.
func TestConcurrentHooks(t *testing.T) {
	fakeTurns(t)
	var mu sync.Mutex
	last, kept := int64(0), ""
	turnHerdr = func(_ time.Duration, args ...string) ([]byte, error) {
		if args[0] != "workspace" {
			return nil, errors.New("not now")
		}
		mu.Lock()
		defer mu.Unlock()
		if seq, _ := strconv.ParseInt(args[6], 10, 64); seq > last {
			last, kept = seq, args[8]
		}
		return nil, nil
	}
	var wg sync.WaitGroup
	for pane := range 4 {
		for turn := range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := hookPayload{Event: "Stop", SessionID: fmt.Sprint("s", pane), PromptID: fmt.Sprint("p", turn),
					LastMessage: fmt.Sprintf("Pane %d turn %d?", pane, turn)}
				handleHook(fmt.Sprintf("w1:p%d", pane), p, time.Now())
			}()
		}
	}
	wg.Wait()
	var states []turnState
	for _, pane := range turnPanes("w1") {
		states = append(states, readTurn(pane))
	}
	if best, ok := mostUrgent(states); !ok || len(states) != 4 || kept != "stop="+best.Text {
		t.Errorf("herdr keeps %q, the files of %d panes say %q", kept, len(states), best.Text)
	}
}

// event runs herdr's status event for a pane.
func (h *fakeHerdr) event(t *testing.T, pane, status string) {
	t.Helper()
	t.Setenv("HERDR_PLUGIN_EVENT_JSON", `{"event":"pane_agent_status_changed","data":{"pane_id":"`+pane+`","agent_status":"`+status+`"}}`)
	if runStatus() != 0 {
		t.Error("exit")
	}
}

func setTurn(pane string, s turnState, age time.Duration) {
	s.At = time.Now().Add(-age).UnixNano()
	writeJSONFile(turnFile(pane), s)
}

func TestMovedPaneSessionEnd(t *testing.T) {
	h := fakeTurns(t)
	run1("UserPromptSubmit", "")
	h.pane = "w5:p9"
	run1("Stop", `"last_assistant_message":"Push?"`)
	run1("UserPromptSubmit", `"prompt_id":"p2"`)
	h.gets, h.calls = 0, nil
	for range 5 {
		run1("PreToolUse", `"prompt_id":"p2",`+bashInput)
	}
	if h.gets != 0 {
		t.Errorf("%d reads of the pane for tools that change nothing", h.gets)
	}
	run1("SessionEnd", `"prompt_id":"p2"`)
	h.want(t, cleared("w5"))
}

func TestStartupMarkWaitsForEveryAgent(t *testing.T) {
	h := fakeTurns(t)
	setTurn("w1:p1", turnState{Kind: turnUser, Text: "needs you: Push?"}, time.Minute)
	setTurn("w1:p2", turnState{Kind: turnStopped, Text: textStopped}, time.Minute)
	writeText(unpublishedFile("w1"), "0")
	h.agents, h.status = `{"agent":"claude","pane_id":"w1:p2"}`, "idle"
	h.event(t, "w1:p2", "idle")
	h.agents += `,{"agent":"claude","pane_id":"w1:p1"}`
	h.event(t, "w1:p1", "idle")
	h.want(t, shown("w1", "stopped", textStopped), shown("w1", "user", "needs you: Push?"))
	if unpublished("w1") {
		t.Error("the mark goes once every agent shows")
	}
}

func TestQuestionAfterALongTurn(t *testing.T) {
	// The screen passes through idle while the dialog replaces the spinner; the
	// hooks of the dialog come right after, whether or not the event waits.
	h := fakeTurns(t)
	h.agents, h.status = `{"agent":"claude","pane_id":"w1:p1"}`, "idle"
	setTurn("w1:p1", turnState{Kind: turnWorking, Text: textWorking, Session: "s1", Prompt: "p1"}, time.Minute)
	hooks := func() {
		run1("PreToolUse", askInput)
		run1("PermissionRequest", askInput)
		h.status = "blocked"
	}
	h.during = hooks
	h.event(t, "w1:p1", "idle")
	if h.during != nil {
		hooks()
	}
	if got := readTurn("w1:p1").Text; got != "needs you: Which database?" {
		t.Errorf("the question is lost: %q", got)
	}
}

func TestRunStatus(t *testing.T) {
	const pane = "w1:p1"
	working := turnState{Kind: turnWorking, Text: textWorking, Session: "s1"}
	dialog := turnState{Kind: turnUser, Text: "needs you: permission", Session: "s1", Dialog: true}
	seen := dialog
	seen.Seen, seen.Blocked = true, true
	question := turnState{Kind: turnUser, Text: "needs you: Push?", Session: "s1"}
	cases := []struct {
		name       string
		from       turnState
		age        time.Duration
		event, now string // what herdr reports, and what it says when asked
		lost       int
		want       string
	}{
		{"approved", seen, time.Minute, "working", "working", 0, textWorking},
		{"approved at once", dialog, 100 * time.Millisecond, "working", "working", 0, textWorking},
		{"approved, the first reads fail", dialog, time.Minute, "working", "working", 2, textWorking},
		{"dismissed", seen, time.Minute, "idle", "done", 0, textStopped},
		{"still open", seen, time.Minute, "idle", "blocked", 0, dialog.Text},
		{"a dialog herdr never saw", dialog, time.Minute, "idle", "idle", 0, dialog.Text},
		{"interrupted", working, time.Minute, "done", "done", 0, textStopped},
		{"interrupted at once", working, 100 * time.Millisecond, "done", "done", 0, textStopped},
		{"idle for an instant", working, time.Minute, "idle", "working", 0, textWorking},
		{"a dialog with no hook", working, time.Minute, "blocked", "blocked", 0, textBlocked},
		{"blocked for an instant", working, time.Minute, "blocked", "working", 0, textWorking},
		{"idle, then a dialog with no hook", working, time.Minute, "idle", "blocked", 0, textBlocked},
		{"a question in the text", question, time.Minute, "blocked", "blocked", 0, question.Text},
	}
	for _, c := range cases {
		h := fakeTurns(t)
		h.agents, h.status, h.lost = `{"agent":"claude","pane_id":"w1:p1"}`, c.now, c.lost
		setTurn(pane, c.from, c.age)
		h.event(t, pane, c.event)
		if got := readTurn(pane).Text; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if n := len(h.calls); (n == 1) != (c.want != c.from.Text) {
			t.Errorf("%s: %d reports", c.name, n)
		}
		if h.clock > 5*turnGrace {
			t.Errorf("%s: waited %s", c.name, h.clock)
		}
	}

	// herdr's done beats the Stop hook of a long turn: only the Stop shows.
	h := fakeTurns(t)
	h.agents, h.status = `{"agent":"claude","pane_id":"w1:p1"}`, "done"
	setTurn(pane, working, time.Minute)
	h.during = func() { run1("Stop", `"last_assistant_message":"Push?"`) }
	h.event(t, pane, "done")
	h.want(t, shown("w1", "user", "needs you: Push?"))
	h.event(t, "w1:p9", "working") // a pane with no hooks
	h.want(t)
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
		writeJSONFile(turnFile("w1:p1"), turnState{Kind: turnUser, Text: "needs you: x", At: old}) // killed
		writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // interrupted
		writeJSONFile(turnFile("w9:p1"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // closed space
		writeText(unpublishedFile("w9"), "1")
		writeText(movedFile("w9:p1"), "w9:p2")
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
	if unpublished("w9") || readText(movedFile("w9:p1")) != "" {
		t.Error("a closed space leaves nothing behind")
	}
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

// noHerdr leaves no herdr to run, and fails the test if a hook tries.
func noHerdr(t *testing.T) {
	t.Helper()
	fakeTurns(t)
	t.Setenv("HERDR_BIN_PATH", "")
	t.Setenv("PATH", t.TempDir())
	turnHerdr = func(_ time.Duration, args ...string) ([]byte, error) {
		t.Errorf("herdr %v must not run", args)
		return nil, errors.New("no herdr")
	}
}

// turnFiles are the names in the turns directory of a state dir.
func turnFiles(t *testing.T, dir string) string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(dir, "turns"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

// A Desktop terminal's turn is only its state file, under the name the app's
// sidebar reads.
func TestDesktopHook(t *testing.T) {
	noHerdr(t)
	t.Setenv("HERDR_PANE_ID", "hc:probe")
	run1("UserPromptSubmit", "")
	if got := readTurn("desktop-probe:p1"); got.Kind != turnWorking {
		t.Errorf("after a prompt: %+v", got)
	}
	run1("PreToolUse", bashInput)
	run1("Stop", `"last_assistant_message":"Should I continue?"`)
	if got := readTurn("desktop-probe:p1"); got.Kind != turnUser || got.Text != "needs you: Should I continue?" {
		t.Errorf("after a question: %+v", got)
	}
	// Another terminal has a lock of its own.
	t.Setenv("HERDR_PANE_ID", "hc:t2")
	run1("UserPromptSubmit", "")
	if got := turnFiles(t, stateDir); got != "desktop-probe.lock desktop-probe:p1.json desktop-t2.lock desktop-t2:p1.json" {
		t.Errorf("files: %s", got)
	}
}

// The id desktop-turn.sh makes up for the terminal is the same pane.
func TestDesktopHookLegacyID(t *testing.T) {
	noHerdr(t)
	t.Setenv("HERDR_BIN_PATH", "/usr/bin/true")
	t.Setenv("HERDR_PANE_ID", "desktop-probe:p1")
	run1("UserPromptSubmit", "")
	if got := readTurn("desktop-probe:p1"); got.Kind != turnWorking {
		t.Errorf("under the made-up id: %+v", got)
	}
	t.Setenv("HERDR_PANE_ID", "hc:probe")
	run1("Stop", "")
	if got := readTurn("desktop-probe:p1"); got.Kind != turnStopped {
		t.Errorf("state: %+v", got)
	}
	if got := turnFiles(t, stateDir); got != "desktop-probe.lock desktop-probe:p1.json" {
		t.Errorf("files: %s", got)
	}
}

// With no state dir injected the native id goes where the app looks, not to
// the directory asmeta's caches are in.
func TestDesktopHookStateDir(t *testing.T) {
	noHerdr(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	t.Setenv("HERDR_PLUGIN_STATE_DIR", "")
	t.Setenv("HERDR_PANE_ID", "hc:probe")
	stateDir = stateDirFor("asmeta")
	run1("UserPromptSubmit", "")
	if got := turnFiles(t, filepath.Join(home, ".local", "state", "herdr-desktop")); got != "desktop-probe.lock desktop-probe:p1.json" {
		t.Errorf("files: %q", got)
	}
}

func TestDesktopHookIgnores(t *testing.T) {
	noHerdr(t)
	for _, id := range []string{"hc:", "hc:../x", "hc:a:b"} {
		t.Setenv("HERDR_PANE_ID", id)
		run1("UserPromptSubmit", "")
	}
	if got := turnFiles(t, stateDir); got != "" {
		t.Errorf("files: %s", got)
	}
}

// The pending list only shows in $stop, which Desktop does not have.
func TestDesktopHookQueuesNoPending(t *testing.T) {
	noHerdr(t)
	on := filepath.Join(t.TempDir(), "pending")
	writeText(on, "on")
	t.Setenv("ASMETA_PENDING_FILE", on)
	t.Setenv("HERDR_PANE_ID", "hc:probe")
	old := startPendingDrain
	startPendingDrain = func() error { t.Error("a drain started"); return nil }
	t.Cleanup(func() { startPendingDrain = old })
	run1("Stop", `"transcript_path":"/x/s1.jsonl"`)
	if len(pendingQueued()) != 0 {
		t.Error("a stop was queued")
	}
}
