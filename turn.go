package main

// Why each workspace's Claude agent stopped. herdr's own state says idle or
// done for a question nobody answered, a background job that will wake the
// agent, an API error and finished work alike; $stop tells them apart.
//
// Two entries feed it, both cheap and with no network:
//
//	asmeta --hook    a Claude Code hook, its JSON on stdin (HERDR_PANE_ID
//	                 names the pane)
//	asmeta --status  herdr's pane.agent_status_changed event. Claude Code
//	                 fires no hook when the user approves a permission or
//	                 interrupts a turn; herdr sees both on the screen.
//
// Each pane keeps its last state in turns/<pane id>.json. The workspace shows
// the most urgent of its panes as $stop (the text) and $stop_kind, reported
// under a source of their own (turnSource), so they never mix with the
// regular token set and are never replayed from published/.
//
// The hooks run async, so two events a few milliseconds apart may be handled
// in either order, and the payload carries no timestamp. It does carry a
// prompt_id per turn; together with turnGrace it tells a late event from a
// new one (turnState.next). Whatever is not known for sure reads as
// "paró: sin revisar", never as something more precise.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	turnSource = "asmeta-turn"
	// stopMax is the longest $stop, in characters.
	stopMax = 80
	// turnGrace is how long a state holds against an event that may only be
	// late: async hooks of one turn arrive within milliseconds of each other.
	turnGrace = 2 * time.Second
	// turnHerdrBudget bounds all the herdr calls of one hook together.
	turnHerdrBudget = 2 * time.Second
	turnLockWait    = 2 * time.Second
)

const (
	turnWorking = "working"
	turnWaiting = "waiting"
	turnUser    = "user"
	turnFailed  = "failed"
	turnStopped = "stopped"
)

const (
	textWorking = "trabajando"
	textFailed  = "se cortó"
	textStopped = "paró: sin revisar"
)

// turnUrgency orders the kinds when a workspace has several agents.
var turnUrgency = map[string]int{turnUser: 5, turnFailed: 4, turnWaiting: 3, turnStopped: 2, turnWorking: 1}

// turnState is the last known state of one pane's agent.
type turnState struct {
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	Session    string `json:"session"`
	Transcript string `json:"transcript_path"`
	At         int64  `json:"at"` // unix nanoseconds of the event that set it
	Prompt     string `json:"prompt_id,omitempty"`
	PrevPrompt string `json:"prev_prompt_id,omitempty"`
	// Dialog marks a user state raised by an open dialog (a permission, a
	// question, a plan), not by a message that ends in a question.
	Dialog     bool   `json:"dialog,omitempty"`
	DialogTool string `json:"dialog_tool,omitempty"`
	DialogKey  string `json:"dialog_key,omitempty"` // hash of the tool's input
	// Blocked says herdr recognized the open dialog, so its next status
	// change means the dialog was closed.
	Blocked bool `json:"blocked,omitempty"`
}

// hookPayload is what asmeta reads of a Claude Code hook's input.
type hookPayload struct {
	Event            string          `json:"hook_event_name"`
	SessionID        string          `json:"session_id"`
	Transcript       string          `json:"transcript_path"`
	PromptID         string          `json:"prompt_id"`
	AgentID          string          `json:"agent_id"`
	ToolName         string          `json:"tool_name"`
	ToolInput        json.RawMessage `json:"tool_input"`
	NotificationType string          `json:"notification_type"`
	LastMessage      string          `json:"last_assistant_message"`
	BackgroundTasks  []hookTask      `json:"background_tasks"`
	SessionCrons     []hookCron      `json:"session_crons"`
}

type hookTask struct {
	Type        string `json:"type"`
	Status      string `json:"status"`
	Description string `json:"description"`
	Command     string `json:"command"`
}

type hookCron struct {
	Prompt string `json:"prompt"`
}

// ---- the mapping: one event to one state ----

// next is the state after a hook event; false when the event changes nothing.
func (t turnState) next(p hookPayload, now time.Time) (turnState, bool) {
	if t.Session != p.SessionID {
		t = turnState{} // left by an earlier session of the pane
	}
	recent := t.Kind != "" && now.UnixNano()-t.At < int64(turnGrace)
	if recent && p.PromptID != "" && p.PromptID == t.PrevPrompt {
		return t, false // a late event of the turn before
	}
	to := turnState{Kind: turnWorking, Text: textWorking}
	switch p.Event {
	case "UserPromptSubmit":
		// Also what a background task or a cron that wakes the agent fires.
		if p.PromptID != "" && p.PromptID == t.Prompt && t.Kind != turnWorking {
			return t, false // its own turn already went further
		}
	case "PreToolUse":
		if p.ToolName == "AskUserQuestion" || p.ToolName == "ExitPlanMode" {
			to = dialogState(p)
		} else if t.Kind == turnUser || (t.Kind != turnWorking && recent) {
			return t, false
		}
	case "PostToolUse", "PostToolUseFailure":
		if t.Dialog {
			if !t.closedBy(p) {
				return t, false // a parallel tool; the dialog is still open
			}
		} else if t.Kind != turnWorking && recent {
			return t, false
		}
	case "PermissionRequest":
		to = dialogState(p)
	case "Notification":
		switch {
		case p.NotificationType == "permission_prompt" && t.Kind != turnUser:
			to = turnState{Kind: turnUser, Text: "te espera: permiso", Dialog: true}
		case p.NotificationType == "idle_prompt" && t.Kind == turnWorking:
			to = turnState{Kind: turnStopped, Text: textStopped}
		default:
			return t, false
		}
	case "Stop":
		to = stopState(p)
	case "StopFailure":
		to = turnState{Kind: turnFailed, Text: textFailed}
	default:
		return t, false
	}
	to.Session, to.Transcript, to.At = p.SessionID, p.Transcript, now.UnixNano()
	to.Prompt, to.PrevPrompt = t.Prompt, t.PrevPrompt
	if p.PromptID != "" && p.PromptID != t.Prompt {
		to.Prompt, to.PrevPrompt = p.PromptID, t.Prompt
	}
	if to.Kind == t.Kind && to.Text == t.Text && to.Prompt == t.Prompt &&
		to.Dialog == t.Dialog && to.DialogTool == t.DialogTool && to.DialogKey == t.DialogKey {
		return t, false
	}
	return to, true
}

// withStatus is the state after herdr reports the pane's agent status, for
// what no hook tells: an approved permission (working again) and an
// interrupted turn or a dismissed dialog (idle or done). herdr reads the
// screen, so its word counts only for those two.
func (t turnState) withStatus(status string, now time.Time) (turnState, bool) {
	settled := now.UnixNano()-t.At >= int64(turnGrace)
	switch status {
	case "blocked":
		if !t.Dialog || t.Blocked {
			return t, false
		}
		t.Blocked = true
		return t, true
	case "working":
		if !t.Dialog || !(t.Blocked || settled) {
			return t, false
		}
		t.Kind, t.Text = turnWorking, textWorking
	case "idle", "done":
		if !(t.Kind == turnWorking && settled) && !(t.Dialog && t.Blocked) {
			return t, false
		}
		t.Kind, t.Text = turnStopped, textStopped
	default:
		return t, false
	}
	t.At, t.Dialog, t.DialogTool, t.DialogKey, t.Blocked = now.UnixNano(), false, "", "", false
	return t, true
}

// closedBy says whether a finished tool is the one the open dialog was about.
// The answers of a question and an approved plan come back with another
// input than they were asked with, so those two match by name.
func (t turnState) closedBy(p hookPayload) bool {
	if t.DialogTool == "" {
		return true
	}
	if t.DialogTool != p.ToolName {
		return false
	}
	return p.ToolName == "AskUserQuestion" || p.ToolName == "ExitPlanMode" || t.DialogKey == inputKey(p.ToolInput)
}

func inputKey(input json.RawMessage) string {
	sum := sha256.Sum256(input)
	return hex.EncodeToString(sum[:8])
}

// dialogState is the state of a pane with a dialog open for a tool.
func dialogState(p hookPayload) turnState {
	var in struct {
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
		Description string `json:"description"`
		Command     string `json:"command"`
		FilePath    string `json:"file_path"`
	}
	_ = json.Unmarshal(p.ToolInput, &in)
	what := ""
	switch {
	case p.ToolName == "ExitPlanMode":
		what = "aprobar el plan"
	case p.ToolName == "AskUserQuestion":
		what = "una respuesta"
		if len(in.Questions) > 0 && oneLine(in.Questions[0].Question) != "" {
			what = in.Questions[0].Question
		}
	default:
		file := ""
		if in.FilePath != "" {
			file = p.ToolName + " " + filepath.Base(in.FilePath)
		}
		what = "permiso: " + firstText(in.Description, in.Command, file, p.ToolName)
	}
	return turnState{Kind: turnUser, Text: stopText("te espera: ", what),
		Dialog: true, DialogTool: p.ToolName, DialogKey: inputKey(p.ToolInput)}
}

// stopState is the state a finished turn leaves: a question beats a
// background job, and with neither nobody has checked why it stopped.
func stopState(p hookPayload) turnState {
	if q := closingQuestion(p.LastMessage); q != "" {
		return turnState{Kind: turnUser, Text: stopText("te espera: ", q)}
	}
	for _, t := range p.BackgroundTasks {
		if t.Status != "running" && t.Status != "pending" {
			continue
		}
		if t.Type == "shell" && neverEnds(t.Command) {
			continue
		}
		return turnState{Kind: turnWaiting, Text: stopText("espera: ", firstText(t.Description, t.Command, t.Type))}
	}
	if len(p.SessionCrons) > 0 {
		return turnState{Kind: turnWaiting, Text: stopText("espera: ", "cron "+p.SessionCrons[0].Prompt)}
	}
	return turnState{Kind: turnStopped, Text: textStopped}
}

// reServer matches a shell that is a server, a tunnel or a watcher: it never
// ends, so it will not wake the agent.
var reServer = regexp.MustCompile(`(?:^|[\s:;&|("'-])(?:dev|serve|start|watch)(?:$|[\s:;&|)"'])|http\.server|compose\s+(?:\S+\s+)*up\b|port-forward|tail\s+(?:\S+\s+)*-[fF]`)

// reCIWatch matches the gh commands that watch a CI run: they do end.
var reCIWatch = regexp.MustCompile(`\bgh\s+(?:run\s+watch|pr\s+checks)\b`)

func neverEnds(command string) bool {
	return reServer.MatchString(command) && !reCIWatch.MatchString(command)
}

// closingQuestion is the question a message ends with, "" when its last line
// (outside code blocks) is not one.
func closingQuestion(msg string) string {
	last, fence := "", ""
	for _, l := range strings.Split(msg, "\n") {
		l = strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(l, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~") {
			fence = l[:3]
			continue
		}
		if l != "" {
			last = l
		}
	}
	last = strings.TrimRight(last, "*_)\"'”» ")
	if strings.Count(last, "`")%2 == 1 || !strings.HasSuffix(last, "?") {
		return "" // an unclosed backtick: that "?" is code
	}
	last = oneLine(strings.NewReplacer("**", "", "__", "", "`", "").Replace(last))
	last = strings.TrimLeft(last, "#>-*• ")
	fields := strings.Fields(last)
	if strings.Contains(fields[len(fields)-1], "://") {
		return ""
	}
	// Only the question, without the sentences before it.
	if i := strings.LastIndex(last, "¿"); i >= 0 {
		return last[i:]
	}
	start := 0
	for _, end := range []string{". ", "! ", "? "} {
		if i := strings.LastIndex(last, end); i >= 0 {
			start = max(start, i+len(end))
		}
	}
	return last[start:]
}

// oneLine is s on a single line, with its blanks collapsed.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// firstText is the first of the candidates that says something.
func firstText(candidates ...string) string {
	for _, c := range candidates {
		if c = oneLine(c); c != "" {
			return c
		}
	}
	return ""
}

// stopText is a $stop value: one line, at most stopMax characters.
func stopText(prefix, what string) string {
	s := prefix + oneLine(what)
	if cut := cutRunes(s, stopMax); cut != s {
		return strings.TrimRight(cutRunes(s, stopMax-1), " ") + "…"
	}
	return s
}

// ---- the files: one per pane, one lock per workspace ----

var rePane = regexp.MustCompile(`^[A-Za-z0-9_-]+:[A-Za-z0-9_-]+$`)

func turnsDir() string { return filepath.Join(stateDir, "turns") }

func turnFile(pane string) string { return filepath.Join(turnsDir(), pane+".json") }

// paneWorkspace is the workspace part of a pane id ("wX8" of "wX8:p1").
func paneWorkspace(pane string) string {
	ws, _, _ := strings.Cut(pane, ":")
	return ws
}

// turnPanes are the panes with a state file, of one workspace or, with "",
// of all.
func turnPanes(ws string) []string {
	entries, _ := os.ReadDir(turnsDir())
	var panes []string
	for _, e := range entries {
		pane, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && rePane.MatchString(pane) && (ws == "" || paneWorkspace(pane) == ws) {
			panes = append(panes, pane)
		}
	}
	return panes
}

func readTurn(pane string) turnState {
	var t turnState
	readJSONFile(turnFile(pane), &t)
	return t
}

// turnOld says whether a pane's state may be dropped when herdr does not list
// its agent: herdr takes a moment to detect a new one.
func turnOld(pane string) bool {
	return time.Now().UnixNano()-readTurn(pane).At > int64(10*time.Second)
}

// lockTurns takes the workspace's lock, waiting at most turnLockWait. The
// kernel releases it if the process dies.
func lockTurns(ws string) (unlock func(), ok bool) {
	os.MkdirAll(turnsDir(), 0o755)
	f, err := os.OpenFile(filepath.Join(turnsDir(), ws+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		logf("turn lock: %v", err)
		return nil, false
	}
	for deadline := time.Now().Add(turnLockWait); ; time.Sleep(5 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { f.Close() }, true
		}
		if time.Now().After(deadline) {
			f.Close()
			logf("turn lock of %s is busy", ws)
			return nil, false
		}
	}
}

// ---- publishing ----

// turnHerdr runs herdr within what is left of a hook's budget. Tests
// replace it.
var turnHerdr = func(deadline time.Time, args ...string) ([]byte, error) {
	return herdrExec(max(time.Until(deadline), time.Millisecond), args...)
}

// mostUrgent is the state a workspace shows; false when it has none.
func mostUrgent(states []turnState) (turnState, bool) {
	var best turnState
	for _, t := range states {
		u, b := turnUrgency[t.Kind], turnUrgency[best.Kind]
		if u > b || (u == b && t.At > best.At) {
			best = t
		}
	}
	return best, best.Kind != ""
}

// publishStop reports a workspace's $stop, or clears it when no agent is
// left. Call it with the workspace's lock held: the sequence number is the
// clock, so herdr drops a report that lost a race.
func publishStop(ws string, states []turnState, deadline time.Time) {
	args := []string{"workspace", "report-metadata", ws, "--source", turnSource,
		"--seq", strconv.FormatInt(time.Now().UnixNano(), 10)}
	if t, ok := mostUrgent(states); ok {
		args = append(args, "--token", "stop="+t.Text, "--token", "stop_kind="+t.Kind)
	} else {
		args = append(args, "--clear-token", "stop", "--clear-token", "stop_kind")
	}
	if _, err := turnHerdr(deadline, args...); err != nil {
		logf("stop report failed for %s: %v", ws, err)
	}
}

// publishAfterEvent publishes the workspace of the pane an event came from.
// The other panes count only while herdr still lists an agent in them; a
// pane alone in its workspace needs no such check.
func publishAfterEvent(pane string) {
	deadline := time.Now().Add(turnHerdrBudget)
	ws := paneWorkspace(pane)
	panes := turnPanes(ws)
	var live map[string]string
	for _, p := range panes {
		if p == pane {
			continue
		}
		if out, err := turnHerdr(deadline, "agent", "list"); err == nil {
			_, _, live = parseAgentList(out)
		}
		break
	}
	var states []turnState
	for _, p := range panes {
		if _, ok := live[p]; ok || live == nil || p == pane {
			states = append(states, readTurn(p))
		}
	}
	publishStop(ws, states, deadline)
}

// refreshStops brings $stop of the workspaces in line with the agents herdr
// lists now: a pane that was closed, or whose Claude was killed, fires no
// SessionEnd. On startup agents may still be coming back, so there the files
// of a workspace that exists are kept, only not shown.
func refreshStops(list wsList, ids []string, startup bool) {
	ensureAgents()
	exists := map[string]bool{}
	for _, w := range list.Result.Workspaces {
		exists[w.ID] = true
	}
	for _, pane := range turnPanes("") {
		if ws := paneWorkspace(pane); !exists[ws] && turnOld(pane) {
			os.Remove(turnFile(pane))
			os.Remove(filepath.Join(turnsDir(), ws+".lock"))
		}
	}
	for _, id := range ids {
		if !exists[id] {
			continue
		}
		unlock, ok := lockTurns(id)
		if !ok {
			continue
		}
		var states []turnState
		for _, pane := range turnPanes(id) {
			t := readTurn(pane)
			now := time.Now()
			if agentPanes != nil {
				status, live := agentPanes[pane]
				if !live {
					if !startup && turnOld(pane) {
						os.Remove(turnFile(pane))
					}
					continue
				}
				if status != "working" || t.Blocked {
					if s, changed := t.withStatus(status, now); changed {
						t = s
						writeJSONFile(turnFile(pane), t)
					}
				}
			}
			states = append(states, t)
		}
		publishStop(id, states, time.Now().Add(turnHerdrBudget))
		unlock()
	}
}

// ---- entries ----

// runHook handles one Claude Code hook. It always exits 0 and prints nothing
// on stdout: a hook must never get in the agent's way.
func runHook(stdin io.Reader) int {
	pane := os.Getenv("HERDR_PANE_ID")
	if pane == "" || os.Getenv("HERDR_ENV") != "1" {
		return 0
	}
	// A headless `claude -p` run from a pane's shell inherits the pane but is
	// not its agent.
	if strings.HasPrefix(os.Getenv("CLAUDE_CODE_ENTRYPOINT"), "sdk-") {
		return 0
	}
	now := time.Now()
	var p hookPayload
	if err := json.NewDecoder(stdin).Decode(&p); err != nil {
		logf("hook payload: %v", err)
		return 0
	}
	if p.AgentID != "" || p.SessionID == "" || !rePane.MatchString(pane) {
		return 0
	}
	// The common case, a tool of an agent already working, takes no lock.
	if p.Event != "SessionEnd" {
		if _, changed := readTurn(pane).next(p, now); !changed {
			return 0
		}
	}
	unlock, ok := lockTurns(paneWorkspace(pane))
	if !ok {
		return 0
	}
	defer unlock()
	t := readTurn(pane)
	if p.Event == "SessionEnd" {
		if t.Session != p.SessionID {
			return 0 // another session already took the pane
		}
		os.Remove(turnFile(pane))
		publishAfterEvent(pane)
		return 0
	}
	if t, changed := t.next(p, now); changed {
		writeJSONFile(turnFile(pane), t)
		publishAfterEvent(pane)
	}
	return 0
}

// runStatus handles herdr's pane.agent_status_changed event.
func runStatus() int {
	var e struct {
		Data struct {
			PaneID string `json:"pane_id"`
			Status string `json:"agent_status"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(os.Getenv("HERDR_PLUGIN_EVENT_JSON")), &e) != nil || !rePane.MatchString(e.Data.PaneID) {
		return 0
	}
	pane := e.Data.PaneID
	if _, changed := readTurn(pane).withStatus(e.Data.Status, time.Now()); !changed {
		return 0
	}
	unlock, ok := lockTurns(paneWorkspace(pane))
	if !ok {
		return 0
	}
	defer unlock()
	t := readTurn(pane)
	next, changed := t.withStatus(e.Data.Status, time.Now())
	if !changed {
		return 0
	}
	if next.Kind != t.Kind && !statusStillIs(pane, e.Data.Status) {
		return 0 // the event is old news
	}
	writeJSONFile(turnFile(pane), next)
	if next.Kind != t.Kind {
		publishAfterEvent(pane)
	}
	return 0
}

// statusStillIs says whether herdr still reports the status an event carried
// (idle and done are one: they differ only in whether the user looked).
func statusStillIs(pane, status string) bool {
	out, err := turnHerdr(time.Now().Add(turnHerdrBudget), "pane", "get", pane)
	if err != nil {
		return false
	}
	var r struct {
		Result struct {
			Pane struct {
				Status string `json:"agent_status"`
			} `json:"pane"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &r) != nil {
		return false
	}
	resting := func(s string) bool { return s == "idle" || s == "done" }
	return r.Result.Pane.Status == status || (resting(status) && resting(r.Result.Pane.Status))
}
