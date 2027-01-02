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
//	                 interrupts a turn, nor for some of its dialogs;
//	                 herdr sees all of them on the screen.
//
// A Herdr Desktop terminal (HERDR_PANE_ID=hc:<terminal>) has the same rules but
// nothing to report to: the app reads the state file itself (desktopPane), so
// its hooks never run herdr.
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
// "stopped: not checked", never as something more precise.
//
// The lock covers only reading and writing a state file, never a herdr call,
// so a slow server cannot make a hook lose its event. Reports need no lock:
// each takes its sequence number before it reads the files, so the highest
// one, which is the one herdr keeps, saw every state written before it. One
// that fails leaves a mark (unpublished) and the next event tries again.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	// turnUndetected is how long a pane counts although herdr lists no agent
	// in it: detecting a new one takes a moment.
	turnUndetected = 10 * time.Second
	// The bounds of one herdr read and of one report, within a hook.
	turnReadTimeout   = time.Second
	turnReportTimeout = 2 * time.Second
	turnLockWait      = 2 * time.Second
	// turnRetry is the pause after a herdr read that failed.
	turnRetry = 250 * time.Millisecond
)

const (
	turnWorking = "working"
	turnWaiting = "waiting"
	turnUser    = "user"
	turnFailed  = "failed"
	turnStopped = "stopped"
)

const (
	textWorking = "working"
	textFailed  = "cut off"
	textStopped = "stopped: not checked"
	textBlocked = "needs you: check the pane"
)

// turnUrgency orders the kinds when a workspace has several agents.
var turnUrgency = map[string]int{turnUser: 5, turnFailed: 4, turnWaiting: 3, turnStopped: 2, turnWorking: 1}

// turnState is the last known state of one pane's agent. After a SessionEnd
// it stays for a moment with no Kind, so a late hook of that session does not
// bring it back.
type turnState struct {
	Kind        string `json:"kind"`
	Text        string `json:"text"`
	Session     string `json:"session"`
	PrevSession string `json:"prev_session,omitempty"`
	Transcript  string `json:"transcript_path"`
	At          int64  `json:"at"` // unix nanoseconds of the event that set it
	Prompt      string `json:"prompt_id,omitempty"`
	PrevPrompt  string `json:"prev_prompt_id,omitempty"`
	// Dialog marks a user state raised by an open dialog (a permission, a
	// question, a plan), not by a message that ends in a question.
	Dialog     bool   `json:"dialog,omitempty"`
	DialogTool string `json:"dialog_tool,omitempty"`
	DialogKey  string `json:"dialog_key,omitempty"` // hash of the tool's input
	// Blocked is whether herdr last saw the pane blocked, and Seen whether it
	// did while this dialog was open. herdr knows dialogs by their text and may
	// miss one: only a dialog it saw can it also see closed.
	Blocked bool `json:"blocked,omitempty"`
	Seen    bool `json:"seen,omitempty"`
	// Inferred marks a stop taken from herdr's status. It is a guess, so any
	// hook overrides it.
	Inferred bool `json:"inferred,omitempty"`
	// Said is a hash of the message a plain stop ended with. A Stop hook can
	// make the agent go on and stop again in the same turn: another stop, whose
	// pending list is another one. "" while the list is off: there it would
	// only repeat a report.
	Said string `json:"said,omitempty"`
}

// age is how long before now the state was set.
func (t turnState) age(now time.Time) time.Duration { return time.Duration(now.UnixNano() - t.At) }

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
	recent := t.At != 0 && t.age(now) < turnGrace
	if t.Session != p.SessionID {
		if p.Event == "SessionEnd" || (recent && t.PrevSession == p.SessionID) {
			return t, false // about a session the pane already left
		}
		t, recent = turnState{PrevSession: t.Session}, false
	}
	ends := p.Event == "Stop" || p.Event == "StopFailure" || p.Event == "SessionEnd"
	if recent {
		if t.Kind == "" {
			return t, false // the session has ended
		}
		if p.PromptID != "" && p.PromptID == t.PrevPrompt {
			return t, false // a late event of the turn before
		}
		// A turn that is over is only changed by another end or another turn.
		if t.Kind != turnWorking && !t.Dialog && !t.Inferred && !ends && p.PromptID == t.Prompt {
			return t, false
		}
	}
	to := turnState{Kind: turnWorking, Text: textWorking}
	switch p.Event {
	case "UserPromptSubmit":
		// Also what a background task or a cron that wakes the agent fires.
		if t.Dialog && p.PromptID != "" && p.PromptID == t.Prompt {
			return t, false // late: its own turn already opened a dialog
		}
	case "PreToolUse":
		if p.ToolName == "AskUserQuestion" || p.ToolName == "ExitPlanMode" {
			to = dialogState(p)
		} else if t.Dialog {
			return t, false
		}
	case "PostToolUse", "PostToolUseFailure":
		if t.Dialog && !t.closedBy(p) {
			return t, false // a parallel tool; the dialog is still open
		}
	case "PermissionRequest":
		to = dialogState(p)
	case "Notification":
		switch {
		case p.NotificationType == "permission_prompt" && t.Kind != turnUser:
			// The only word of a subagent's permission. Its message is generic.
			to = turnState{Kind: turnUser, Text: "needs you: permission", Dialog: true}
		case p.NotificationType == "idle_prompt" && (t.Kind == turnWorking || t.Dialog):
			to = turnState{Kind: turnStopped, Text: textStopped}
		default:
			return t, false
		}
	case "Stop":
		to = stopState(p)
	case "StopFailure":
		to = turnState{Kind: turnFailed, Text: textFailed}
	case "SessionEnd":
		if t.Kind == "" {
			return t, false
		}
		to = turnState{}
	default:
		return t, false
	}
	to.Session, to.PrevSession, to.Transcript, to.At = p.SessionID, t.PrevSession, p.Transcript, now.UnixNano()
	to.Blocked, to.Seen = t.Blocked, to.Dialog && t.Blocked
	to.Prompt, to.PrevPrompt = t.Prompt, t.PrevPrompt
	if p.PromptID != "" && p.PromptID != t.Prompt {
		to.Prompt, to.PrevPrompt = p.PromptID, t.Prompt
	}
	if to.Kind == t.Kind && to.Text == t.Text && to.Prompt == t.Prompt && to.Inferred == t.Inferred && (to.Said == "" || to.Said == t.Said) &&
		to.Dialog == t.Dialog && to.DialogTool == t.DialogTool && to.DialogKey == t.DialogKey {
		return t, false
	}
	return to, true
}

// withStatus is the state after herdr reports the pane's agent status, for
// what no hook tells: an approved permission (working again), an interrupted
// turn or a dismissed dialog (idle or done), and a dialog that fires no hook
// (blocked). herdr reads the screen, so its word counts only for those, and
// only once it has held for a moment (runStatus, refreshStops).
func (t turnState) withStatus(status string, now time.Time) (turnState, bool) {
	to := t
	to.Dialog, to.DialogTool, to.DialogKey, to.Seen, to.Inferred, to.Said = false, "", "", false, false, ""
	switch {
	case status == "working" && t.Dialog:
		to.Kind, to.Text = turnWorking, textWorking
	case resting(status) && (t.Kind == turnWorking || t.Seen):
		to.Kind, to.Text, to.Inferred = turnStopped, textStopped, true
	case status == "blocked" && t.Kind == turnWorking:
		to.Kind, to.Text, to.Dialog, to.Seen = turnUser, textBlocked, true, true
	default:
		return t, false
	}
	to.At, to.Blocked = now.UnixNano(), status == "blocked"
	return to, true
}

// withBlocked notes whether herdr sees the pane blocked. It does not change
// what the pane shows.
func (t turnState) withBlocked(blocked bool) (turnState, bool) {
	to := t
	to.Blocked = blocked
	to.Seen = t.Seen || (blocked && t.Dialog)
	return to, to != t
}

// resting is the status of an agent that is not doing anything (idle and done
// differ in whether the user looked).
func resting(status string) bool { return status == "idle" || status == "done" }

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
		what = "approve the plan"
	case p.ToolName == "AskUserQuestion":
		what = "an answer"
		if len(in.Questions) > 0 && oneLine(in.Questions[0].Question) != "" {
			what = in.Questions[0].Question
		}
	default:
		file := ""
		if in.FilePath != "" {
			file = p.ToolName + " " + filepath.Base(in.FilePath)
		}
		what = "permission: " + firstText(in.Description, in.Command, file, p.ToolName)
	}
	return turnState{Kind: turnUser, Text: stopText("needs you: ", what),
		Dialog: true, DialogTool: p.ToolName, DialogKey: inputKey(p.ToolInput)}
}

// stopState is the state a finished turn leaves: a question beats a
// background job, and with neither nobody has checked why it stopped.
func stopState(p hookPayload) turnState {
	if q := closingQuestion(p.LastMessage); q != "" {
		return turnState{Kind: turnUser, Text: stopText("needs you: ", q)}
	}
	for _, t := range p.BackgroundTasks {
		if t.Status != "running" && t.Status != "pending" {
			continue
		}
		if t.Type == "shell" && neverEnds(t.Command) {
			continue
		}
		return turnState{Kind: turnWaiting, Text: stopText("waiting: ", firstText(t.Description, t.Command, t.Type))}
	}
	if len(p.SessionCrons) > 0 {
		return turnState{Kind: turnWaiting, Text: stopText("waiting: ", "cron "+p.SessionCrons[0].Prompt)}
	}
	to := turnState{Kind: turnStopped, Text: textStopped}
	if pendingOn() {
		to.Said = inputKey([]byte(p.LastMessage))
	}
	return to
}

// neverEnds says whether a background shell is a server, a tunnel or a
// watcher: it will not wake the agent. One such command in the line is enough.
func neverEnds(command string) bool {
	for _, c := range reCommandSep.Split(command, -1) {
		if serverCommand(strings.Fields(c)) {
			return true
		}
	}
	return false
}

var (
	reCommandSep = regexp.MustCompile(`[;|&\n]+`)
	reEnvVar     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// scriptRunners run a project's own scripts, where dev, start and watch are
// servers. After any other command those words are arguments.
var scriptRunners = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true, "npx": true, "bunx": true,
	"deno": true, "turbo": true, "nx": true, "next": true, "nuxt": true, "vite": true, "astro": true, "remix": true,
	"wrangler": true, "make": true, "just": true, "task": true, "cargo": true, "webpack": true}

// valueOptions are the options of the scriptRunners that take a value: the
// word after one of them is not the script.
var valueOptions = map[string]bool{"-C": true, "-F": true, "-w": true, "-n": true, "-p": true, "-f": true, "--filter": true,
	"--prefix": true, "--workspace": true, "--cwd": true, "--dir": true, "--env": true, "--mode": true, "--project": true}

// unwrapped is a command without what runs it: a subshell, quotes, variables,
// env, nohup and the like, or a shell's -c.
func unwrapped(words []string) []string {
	var out []string
	for _, w := range words {
		if w = strings.Trim(w, "(){}'\"`"); w != "" {
			out = append(out, w)
		}
	}
	for len(out) > 0 {
		name := filepath.Base(out[0])
		switch {
		case reEnvVar.MatchString(out[0]):
			out = out[1:]
		case slices.Contains([]string{"env", "nohup", "time", "sudo", "exec", "command", "setsid", "nice", "caffeinate"}, name):
			for out = out[1:]; len(out) > 0 && strings.HasPrefix(out[0], "-"); {
				out = out[1:]
			}
		case slices.Contains([]string{"sh", "bash", "zsh"}, name) && len(out) > 1 && reShellC.MatchString(out[1]):
			out = out[2:]
		default:
			return out
		}
	}
	return nil
}

var reShellC = regexp.MustCompile(`^-[a-z]*c$`)

func serverCommand(words []string) bool {
	words = unwrapped(words)
	if len(words) == 0 {
		return false
	}
	name, args := filepath.Base(words[0]), words[1:]
	has := func(wanted ...string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return slices.Contains(wanted, a) })
	}
	switch name {
	case "echo", "printf", "git", "gh":
		return false // gh run watch and gh pr checks --watch end with the run
	case "watch", "serve":
		return true
	case "tail":
		return has("-f", "-F", "--follow")
	}
	if has("--watch", "port-forward", "http.server") {
		return true
	}
	if has("up") && (has("compose") || name == "docker-compose") {
		return !has("-d", "--detach")
	}
	runner := scriptRunners[name]
	for i, a := range args {
		if i > 0 && (valueOptions[args[i-1]] || (!runner && strings.HasPrefix(args[i-1], "-"))) {
			continue // the value of an option
		}
		script, _, _ := strings.Cut(a, ":") // dev:web
		if script == "serve" || (runner && (script == "dev" || script == "start" || script == "watch")) {
			return true
		}
	}
	return false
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
	last = strings.TrimLeft(last, "#-*• ")
	fields := strings.Fields(last)
	if strings.HasPrefix(last, ">") {
		return "" // a quote is not the agent asking
	}
	if end := fields[len(fields)-1]; strings.Contains(end, "://") || strings.HasPrefix(end, "www.") {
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

// ---- Herdr Desktop ----

const (
	desktopID     = "hc:"
	desktopPrefix = "desktop-"
)

// desktopPane is the pane a Desktop terminal plays ("desktop-t7:p1" for
// "hc:t7"), each one in a workspace of its own. The app's sidebar reads
// turns/desktop-<terminal>:p1.json, so the name is a contract. Any other id,
// also one already in that form, comes back as it is.
func desktopPane(id string) string {
	if terminal, ok := strings.CutPrefix(id, desktopID); ok {
		return desktopPrefix + terminal + ":p1"
	}
	return id
}

// onDesktop says whether a pane is a Desktop terminal. herdr's own workspace
// ids have no dash.
func onDesktop(pane string) bool { return strings.HasPrefix(pane, desktopPrefix) }

// desktopStateDir is where the app's sidebar looks for the turns when no state
// directory is injected. It ignores XDG_STATE_HOME, as its reader does.
func desktopStateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "herdr-desktop")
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

// turnChange is what to do with a pane's state file.
type turnChange int

const (
	turnKeep turnChange = iota
	turnSave
	turnDrop
)

// updateTurn applies change to a pane's state under its workspace's lock and
// says whether the file changed.
func updateTurn(pane string, change func(turnState) (turnState, turnChange)) bool {
	unlock, ok := lockTurns(paneWorkspace(pane))
	if !ok {
		return false
	}
	defer unlock()
	t, what := change(readTurn(pane))
	switch what {
	case turnSave:
		writeJSONFile(turnFile(pane), t)
		if readTurn(pane) != t {
			logf("could not write the turn state of %s", pane)
		}
	case turnDrop:
		if err := os.Remove(turnFile(pane)); err != nil {
			logf("could not remove the turn state of %s: %v", pane, err)
		}
	}
	return what != turnKeep
}

// saveIf turns the answer of next and withStatus into an update.
func saveIf(t turnState, changed bool) (turnState, turnChange) {
	if changed {
		return t, turnSave
	}
	return t, turnKeep
}

// lockTurns takes the workspace's lock, waiting at most turnLockWait. The
// kernel releases it if the process dies. The lock file is never removed: a
// new one would not exclude whoever holds the old one.
func lockTurns(ws string) (unlock func(), ok bool) {
	os.MkdirAll(turnsDir(), 0o755)
	f, err := os.OpenFile(filepath.Join(turnsDir(), ws+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		logf("turn lock: %v", err)
		return nil, false
	}
	for deadline := time.Now().Add(turnLockWait); ; time.Sleep(time.Millisecond) {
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

// turnHerdr runs herdr for a turn entry. Tests replace it.
var turnHerdr = herdrExec

// unpublishedFile marks a workspace whose $stop does not say what its files
// do: a report failed (it holds its sequence number), or agents were still to
// be detected on startup (markUndetected).
func unpublishedFile(ws string) string { return filepath.Join(turnsDir(), ws+".unpublished") }

// markUndetected is the mark of a startup that hid a pane. It stays until a
// report hides none: the agents come back one by one.
const markUndetected = "0"

func unpublished(ws string) bool {
	_, err := os.Stat(unpublishedFile(ws))
	return err == nil
}

// mostUrgent is the state a workspace shows; false when it has none.
func mostUrgent(states []turnState) (turnState, bool) {
	var best turnState
	for _, t := range states {
		u, b := turnUrgency[t.Kind], turnUrgency[best.Kind]
		if u == b {
			u, b = stopRank(t.Text), stopRank(best.Text)
		}
		if u > b || (u == b && t.At > best.At) {
			best = t
		}
	}
	return best, best.Kind != ""
}

// publishStop reports a workspace's $stop from its files, or clears it when
// no agent is left. self is the pane an event came from, "" for none: it is
// alive, the others count only while herdr lists a Claude in them. hidden says
// that one did not count.
func publishStop(ws, self string) (hidden bool) {
	seq := time.Now().UnixNano() // before reading: see the file comment
	var states []turnState
	var live map[string]string
	asked := false
	for _, pane := range turnPanes(ws) {
		t := readTurn(pane)
		if t.Kind == "" {
			continue
		}
		if pane != self {
			if !asked {
				asked = true
				out, err := turnHerdr(turnReadTimeout, "agent", "list")
				if err != nil {
					logf("agent list: %v", err)
				} else {
					_, _, live = parseAgentList(out)
				}
			}
			if _, ok := live[pane]; !ok && live != nil && t.age(time.Now()) > turnUndetected {
				hidden = true
				continue
			}
		}
		if t.Kind == turnStopped {
			t.Text = stoppedText(ws, t) // the state file keeps its own
		}
		states = append(states, t)
	}
	args := []string{"workspace", "report-metadata", ws, "--source", turnSource, "--seq", strconv.FormatInt(seq, 10)}
	if t, ok := mostUrgent(states); ok {
		args = append(args, "--token", "stop="+t.Text, "--token", "stop_kind="+t.Kind)
	} else {
		args = append(args, "--clear-token", "stop", "--clear-token", "stop_kind")
	}
	_, err := turnHerdr(turnReportTimeout, args...)
	mark := readText(unpublishedFile(ws)) // usually there is none
	switch failed, _ := strconv.ParseInt(mark, 10, 64); {
	case err != nil:
		logf("stop report failed for %s: %v", ws, err)
		if mark != markUndetected {
			writeText(unpublishedFile(ws), strconv.FormatInt(seq, 10))
		}
	case mark == markUndetected && hidden:
	case mark != "" && failed <= seq:
		os.Remove(unpublishedFile(ws))
	}
	return hidden
}

// refreshStops brings $stop of the workspaces in line with the agents herdr
// lists now: a pane that was closed, or whose Claude was killed, fires no
// SessionEnd. On startup agents may still be coming back, so there the files
// of a workspace that exists are kept, only not shown until herdr detects
// the agent. A state newer than herdr's list is left alone.
func refreshStops(list wsList, ids []string, startup bool) {
	ensureAgents()
	exists, wanted, found := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, w := range list.Result.Workspaces {
		exists[w.ID] = true
	}
	for _, id := range ids {
		wanted[id] = exists[id]
	}
	for _, pane := range turnPanes("") {
		ws := paneWorkspace(pane)
		if exists[ws] && !wanted[ws] {
			continue
		}
		found[ws] = true
		status, live := agentPanes[pane]
		updateTurn(pane, func(t turnState) (turnState, turnChange) {
			settled := t.age(agentsReadAt)
			switch {
			case !exists[ws] || (agentPanes != nil && !live && !startup):
				if settled > turnUndetected {
					return t, turnDrop
				}
			case live && settled >= turnGrace:
				if status == "working" && !t.Seen {
					break // maybe a dialog herdr does not know
				}
				noted, changed := t, false
				if status == "blocked" {
					noted, changed = t.withBlocked(true)
				}
				if to, moved := noted.withStatus(status, time.Now()); moved {
					return to, turnSave
				}
				return saveIf(noted, changed)
			}
			return t, turnKeep
		})
	}
	for _, id := range ids {
		if wanted[id] && (found[id] || unpublished(id)) {
			if publishStop(id, "") && startup {
				// herdr's status event for that pane shows it again.
				writeText(unpublishedFile(id), markUndetected)
			}
		}
	}
	// What closed workspaces leave behind.
	marks, _ := filepath.Glob(filepath.Join(turnsDir(), "*.unpublished"))
	for _, path := range marks {
		if !exists[strings.TrimSuffix(filepath.Base(path), ".unpublished")] {
			os.Remove(path)
		}
	}
	moves, _ := filepath.Glob(filepath.Join(turnsDir(), "*.moved"))
	for _, path := range moves {
		if !exists[paneWorkspace(readText(path))] {
			os.Remove(path)
		}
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
	if strings.HasPrefix(pane, desktopID) && os.Getenv("HERDR_PLUGIN_STATE_DIR") == "" {
		if stateDir = desktopStateDir(); stateDir == "" {
			logf("no home directory for the Desktop turn state")
			return 0
		}
	}
	if pane = desktopPane(pane); onDesktop(pane) {
		handleDesktopHook(pane, p, now)
	} else {
		handleHook(pane, p, now)
	}
	return 0
}

// handleDesktopHook applies a hook of the agent in a Desktop terminal: only
// the state file, with no herdr to ask or to tell. No pending list either,
// whose only outlet is $stop.
func handleDesktopHook(pane string, p hookPayload, now time.Time) {
	// As in handleHook, most events change nothing and need no lock.
	if _, changed := readTurn(pane).next(p, now); !changed {
		return
	}
	updateTurn(pane, func(t turnState) (turnState, turnChange) { return saveIf(t.next(p, now)) })
}

// handleHook applies a hook of the agent that started in pane.
func handleHook(pane string, p hookPayload, now time.Time) {
	// The common case, a tool of an agent already working, reads one file. A
	// pane with no state may be one that moved: only herdr knows.
	known := pane
	if to := readText(movedFile(pane)); rePane.MatchString(to) {
		known = to
	}
	if t := readTurn(known); t.At != 0 {
		if _, changed := t.next(p, now); !changed && !unpublished(paneWorkspace(known)) {
			return
		}
	}
	known = followPane(pane, known, p.SessionID)
	queued := false
	changed := updateTurn(known, func(t turnState) (turnState, turnChange) {
		to, changed := t.next(p, now)
		if changed {
			queued = queuePending(known, to, p.LastMessage)
		}
		return saveIf(to, changed)
	})
	if ws := paneWorkspace(known); changed || unpublished(ws) {
		publishStop(ws, known)
	}
	if queued {
		if err := startPendingDrain(); err != nil {
			logf("pending drain: %v", err)
		}
	}
}

// movedFile holds the current id of a pane that moved to another workspace,
// under the id its shell started with.
func movedFile(pane string) string { return filepath.Join(turnsDir(), pane+".moved") }

// followPane is a pane's id now. pane is HERDR_PANE_ID, the one it had when
// its shell started, and known the last one seen: a pane moved to another
// workspace gets a new id, and herdr still answers to the old one. The state
// of the session left under the known id moves along.
func followPane(pane, known, session string) string {
	now, _, ok := paneNow(pane)
	if !ok || !rePane.MatchString(now) || now == known {
		return known
	}
	if now == pane {
		os.Remove(movedFile(pane))
	} else {
		writeText(movedFile(pane), now)
	}
	var old turnState
	if updateTurn(known, func(t turnState) (turnState, turnChange) {
		if t.At == 0 || (known != pane && t.Session != session) {
			return t, turnKeep // nothing there, or by now another pane's
		}
		old = t
		return t, turnDrop
	}) {
		updateTurn(now, func(t turnState) (turnState, turnChange) {
			return saveIf(old, old.Session == session && t.At < old.At)
		})
		publishStop(paneWorkspace(known), "")
	}
	return now
}

// paneNow asks herdr for a pane's current id and agent status.
func paneNow(pane string) (id, status string, ok bool) {
	var r struct {
		Result struct {
			Pane struct {
				ID     string `json:"pane_id"`
				Status string `json:"agent_status"`
			} `json:"pane"`
		} `json:"result"`
	}
	out, err := turnHerdr(turnReadTimeout, "pane", "get", pane)
	if err == nil {
		err = json.Unmarshal(out, &r)
	}
	if err != nil {
		logf("pane get %s: %v", pane, err)
		return "", "", false
	}
	return r.Result.Pane.ID, r.Result.Pane.Status, true
}

// The clock of runStatus. Tests replace it.
var (
	turnNow   = time.Now
	turnSleep = time.Sleep
)

// runStatus handles herdr's pane.agent_status_changed event. The event may be
// about something older than the state, or come before a hook of the same
// moment has written its own, and it does not repeat. So it is never dropped
// for being early: the state must be turnGrace old, and a status that would
// say more than a dialog was approved must hold for turnGrace too (a screen
// passes through idle while a dialog replaces the spinner). Only then, and if
// herdr still says so, it counts.
func runStatus() int {
	var e struct {
		Data struct {
			PaneID string `json:"pane_id"`
			Status string `json:"agent_status"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(os.Getenv("HERDR_PLUGIN_EVENT_JSON")), &e); err != nil {
		logf("status event: %v", err)
		return 0
	}
	pane, status := e.Data.PaneID, e.Data.Status
	if !rePane.MatchString(pane) {
		return 0
	}
	since := turnNow() // when herdr first said status
	noteBlocked(pane, status)
	changed := false
	// A failed read is tried again; the deadline is for a pane that never rests.
	for reads, deadline := 0, since.Add(5*turnGrace); reads < 3 && !changed && turnNow().Before(deadline); {
		t := readTurn(pane)
		if _, affected := t.withStatus(status, turnNow()); !affected {
			break
		}
		wait := turnGrace - t.age(turnNow())
		if status != "working" {
			wait = max(wait, turnGrace-turnNow().Sub(since))
		}
		if wait > 0 {
			turnSleep(wait)
			continue
		}
		_, now, ok := paneNow(pane)
		if !ok {
			reads++
			turnSleep(turnRetry)
			continue
		}
		if now != status && !(resting(now) && resting(status)) {
			status, since = now, turnNow()
			continue
		}
		changed = updateTurn(pane, func(cur turnState) (turnState, turnChange) {
			if cur.At != t.At {
				return cur, turnKeep // a hook said something newer
			}
			return saveIf(cur.withStatus(now, turnNow()))
		})
	}
	if ws := paneWorkspace(pane); changed || (readTurn(pane).Kind != "" && unpublished(ws)) {
		publishStop(ws, "")
	}
	return 0
}

// noteBlocked keeps whether herdr sees the pane blocked. Two events of one
// moment may be handled in either order, so the note is what herdr says now.
func noteBlocked(pane, status string) {
	t := readTurn(pane)
	if t.At == 0 {
		return
	}
	if _, changes := t.withBlocked(status == "blocked"); !changes {
		return
	}
	if _, now, ok := paneNow(pane); ok {
		status = now
	}
	updateTurn(pane, func(t turnState) (turnState, turnChange) {
		if t.At == 0 {
			return t, turnKeep
		}
		return saveIf(t.withBlocked(status == "blocked"))
	})
}
