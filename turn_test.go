package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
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

// step is an event some time after the first; a status is herdr's.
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
			{20 * ms, "status", "working", "user"}, // herdr has not seen the dialog yet
			{30 * ms, "status", "blocked", "user"},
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
		"a question answered": {
			{0, "PreToolUse", askInput, "user"},
			{1 * ms, "PermissionRequest", askInput, "user"},
			{6 * time.Second, "Notification", `"notification_type":"permission_prompt"`, "user"},
			{7 * time.Second, "PostToolUse", `"tool_name":"AskUserQuestion","tool_input":{"answers":{}}`, "working"},
		},
		"PostToolUse and PreToolUse arrive after the Stop": {
			{0, "UserPromptSubmit", ``, "working"},
			{5 * time.Second, "Stop", ``, "stopped"},
			{5*time.Second + 5*ms, "PostToolUse", bashInput, "stopped"},
			{5*time.Second + 6*ms, "PreToolUse", bashInput, "stopped"},
			{9 * time.Second, "PreToolUse", bashInput, "working"}, // a Stop hook made it go on
		},
		"PostToolUse arrives after a Stop with a question": {
			{0, "Stop", `"last_assistant_message":"Push?"`, "user"},
			{5 * ms, "PostToolUse", bashInput, "user"},
		},
		"the prompt arrives after its own Stop": {
			{0, "Stop", ``, "stopped"},
			{5 * ms, "UserPromptSubmit", ``, "stopped"},
		},
		"the last turn's Stop arrives after the next prompt": {
			{0, "UserPromptSubmit", ``, "working"},
			{5 * time.Second, "UserPromptSubmit", `"prompt_id":"p2"`, "working"},
			{5*time.Second + 5*ms, "Stop", ``, "working"},
			{9 * time.Second, "Stop", `"prompt_id":"p2"`, "stopped"},
		},
		"another session took the pane": {
			{0, "PreToolUse", askInput, "user"},
			{5 * ms, "PreToolUse", `"session_id":"s2",` + bashInput, "working"},
		},
		"an interrupted turn": {
			{0, "UserPromptSubmit", ``, "working"},
			{100 * ms, "status", "idle", "working"}, // about the turn before
			{5 * time.Second, "status", "done", "stopped"},
		},
		"a dismissed permission": {
			{0, "PermissionRequest", bashInput, "user"},
			{100 * ms, "status", "blocked", "user"},
			{5 * time.Second, "status", "idle", "stopped"},
		},
		"herdr does not recognize the dialog": {
			{0, "PermissionRequest", bashInput, "user"},
			{5 * time.Second, "status", "idle", "user"},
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
		"npm run dev": true, "pnpm dev:web": true, "npm start": true, "vitest --watch": true,
		"docker compose -f x.yml up": true, "kubectl port-forward svc/a 80": true, "tail -n 5 -f log": true,
		"sleep 20": false, "go test ./... > /dev/null": false, "./start-job.sh": false,
		"gh run watch 123": false, "gh pr checks 5 --watch": false,
	} {
		if got := neverEnds(command); got != want {
			t.Errorf("neverEnds(%q) = %v", command, got)
		}
	}
}

// fakeTurns points the turn state at a scratch dir and records the herdr
// calls; agents is what `agent list` answers, status what `pane get` does.
func fakeTurns(t *testing.T, agents, status string) *[]string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HERDR_PLUGIN_STATE_DIR", dir)
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	oldDir, oldHerdr := stateDir, turnHerdr
	stateDir = dir
	calls := &[]string{}
	turnHerdr = func(_ time.Time, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		switch {
		case call == "agent list":
			*calls = append(*calls, call)
			return []byte(`{"result":{"agents":[` + agents + `]}}`), nil
		case strings.HasPrefix(call, "pane get"):
			return []byte(`{"result":{"pane":{"agent_status":"` + status + `"}}}`), nil
		}
		i := strings.Index(call, "--seq ")
		_, rest, _ := strings.Cut(call[i+6:], " ")
		*calls = append(*calls, call[:i]+rest)
		return nil, nil
	}
	t.Cleanup(func() { stateDir, turnHerdr = oldDir, oldHerdr })
	return calls
}

func payload(event, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return fmt.Sprintf(`{"hook_event_name":%q,"session_id":"s1","prompt_id":"p1"%s}`, event, fields)
}

const reportPrefix = "workspace report-metadata w1 --source asmeta-turn "

func TestRunHook(t *testing.T) {
	calls := fakeTurns(t, ``, ``)
	hook := func(event, fields string) {
		if code := run1(event, fields); code != 0 {
			t.Errorf("%s: exit %d", event, code)
		}
	}
	hook("UserPromptSubmit", "")
	hook("PreToolUse", bashInput) // no change: no call
	hook("SessionEnd", `"reason":"other"`)
	want := []string{
		reportPrefix + "--token stop=trabajando --token stop_kind=working",
		reportPrefix + "--clear-token stop --clear-token stop_kind",
	}
	if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(*calls, "\n"))
	}
	if len(turnPanes("")) != 0 {
		t.Error("SessionEnd removes the pane's state")
	}
}

func run1(event, fields string) int { return runHook(strings.NewReader(payload(event, fields))) }

func TestRunHookIgnores(t *testing.T) {
	ignored := func(name string) {
		if run1("Stop", "") != 0 || len(turnPanes("")) != 0 {
			t.Errorf("%s must exit 0 and leave no state", name)
		}
	}
	calls := fakeTurns(t, ``, ``)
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
	if len(*calls) != 0 {
		t.Errorf("nothing is reported: %v", *calls)
	}
	if run1("Stop", "") != 0 || len(turnPanes("")) != 1 {
		t.Error("the same event of the pane's own agent is kept")
	}
}

func TestMostUrgentPane(t *testing.T) {
	// p2 asks; p3's agent is gone from herdr although its file says it failed.
	calls := fakeTurns(t, `{"agent":"claude","workspace_id":"w1","pane_id":"w1:p2"}`, ``)
	writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnUser, Text: "te espera: Push?", Session: "s2", At: 1})
	writeJSONFile(turnFile("w1:p3"), turnState{Kind: turnFailed, Text: textFailed, Session: "s3", At: 2})
	writeJSONFile(turnFile("w10:p1"), turnState{Kind: turnUser, Text: "te espera: other", Session: "s4", At: 3})
	run1("UserPromptSubmit", "")
	if got := (*calls)[len(*calls)-1]; got != reportPrefix+"--token stop=te espera: Push? --token stop_kind=user" {
		t.Errorf("the pane that waits for the user wins: %s", got)
	}
	os.Remove(turnFile("w1:p2"))
	run1("StopFailure", "")
	if got := (*calls)[len(*calls)-1]; got != reportPrefix+"--token stop=se cortó --token stop_kind=failed" {
		t.Errorf("got %s", got)
	}
}

func TestRunStatus(t *testing.T) {
	calls := fakeTurns(t, ``, `working`)
	old := time.Now().Add(-time.Minute).UnixNano()
	writeJSONFile(turnFile("w1:p1"), turnState{Kind: turnUser, Text: "te espera: permiso", Dialog: true, Blocked: true, At: old})
	event := func(pane, status string) {
		t.Setenv("HERDR_PLUGIN_EVENT_JSON", `{"event":"pane_agent_status_changed","data":{"pane_id":"`+pane+`","agent_status":"`+status+`"}}`)
		if runStatus() != 0 {
			t.Error("exit")
		}
	}
	event("w1:p9", "working") // a pane with no Claude hooks
	event("w1:p1", "idle")    // herdr says working by now: old news
	if len(*calls) != 0 || readTurn("w1:p1").Kind != turnUser {
		t.Errorf("nothing changes: %v", *calls)
	}
	event("w1:p1", "working")
	if len(*calls) != 1 || !strings.HasSuffix((*calls)[0], "stop_kind=working") {
		t.Errorf("an approved permission works again: %v", *calls)
	}
}

func TestRefreshStops(t *testing.T) {
	calls := fakeTurns(t, ``, ``)
	oldLive, oldSessions, oldPanes, oldRead := liveAgents, agentSessions, agentPanes, liveAgentsRead
	t.Cleanup(func() {
		liveAgents, agentSessions, agentPanes, liveAgentsRead = oldLive, oldSessions, oldPanes, oldRead
	})
	liveAgentsRead = true
	agentPanes = map[string]string{"w1:p2": "idle"}
	old := time.Now().Add(-time.Minute).UnixNano()
	fill := func() {
		*calls = nil
		writeJSONFile(turnFile("w1:p1"), turnState{Kind: turnUser, Text: "te espera: x", At: old}) // killed
		writeJSONFile(turnFile("w1:p2"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // interrupted
		writeJSONFile(turnFile("w9:p1"), turnState{Kind: turnWorking, Text: textWorking, At: old}) // closed space
	}
	list := wsList{}
	list.Result.Workspaces = []wsEntry{{ID: "w1"}, {ID: "w2"}}

	fill()
	refreshStops(list, []string{"w1", "w2", ""}, true)
	if got := turnPanes(""); len(got) != 2 {
		t.Errorf("startup keeps the files of a space that exists: %v", got)
	}
	fill()
	refreshStops(list, []string{"w1", "w2"}, false)
	if got := turnPanes(""); len(got) != 1 || got[0] != "w1:p2" {
		t.Errorf("files left: %v", got)
	}
	want := []string{
		reportPrefix + "--token stop=" + textStopped + " --token stop_kind=stopped",
		"workspace report-metadata w2 --source asmeta-turn --clear-token stop --clear-token stop_kind",
	}
	if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(*calls, "\n"))
	}
	fill()
	agentPanes = nil // herdr did not answer: everything counts
	refreshStops(list, []string{"w1"}, false)
	if len(turnPanes("w1")) != 2 || !strings.HasSuffix((*calls)[0], "stop_kind=user") {
		t.Errorf("herdr unreadable: %v %v", turnPanes("w1"), *calls)
	}
}
