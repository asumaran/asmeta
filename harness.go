package main

// The aswork harness identifies every agent with a worker name (es-1270-f)
// and a task ref (ESHOP-1270#F), recorded in one lineage file per agent.
// harnessFor maps a workspace to those two IDs so they can be published as
// the $harness / $harness_ref tokens. A record names the workspace its agent
// runs in (agent.workspace_id) and that match is exact: a leftover record
// never bleeds into another space sitting in the same checkout. Only a
// record without a workspace (an agent launched outside herdr) matches by
// checkout path.
//
// A record outlives its agent: nothing retires it when the pane closes or
// another Claude takes the pane over (the harness archives records on
// /aw:close, not on exit). So a record naming a workspace counts only while
// herdr still lists an agent with that name; herdr clears a name when its
// agent exits, so the live names are the truth. When herdr cannot be read
// every record counts, as before. A record without a workspace (a native
// subagent, say a verifier that read the main checkout) cannot be checked
// against herdr; it counts until its state is finished (running and
// blocked-on-user are both alive), so a finished verifier does not keep
// naming the checkout it sat in.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// lineageDir is where the aswork harness keeps its lineage records, one JSON
// file per live agent (archived ones move to archive/). Tests point it at a
// fixture directory.
var lineageDir = defaultLineageDir()

func defaultLineageDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "agent-lineage")
}

type lineageRecord struct {
	name, ref   string
	workspaceID string
	worktree    string // realPath'd
	launchedAt  string // ISO timestamp; survives relaunches
}

// lineageRecords memoizes the records for the whole run; one asmeta run
// reads them at most once. nil means not loaded yet.
var lineageRecords []lineageRecord

// liveAgents is the set of agent names herdr lists, read once per run with
// the records; nil when herdr could not be read (then no record is dropped).
// agentSessions is, per workspace, the Claude session id of its most
// recently active claude agent, and agentPanes the status of every pane herdr
// sees a claude agent in (read at agentsReadAt), from the same `herdr agent list` call.
// Tests set them and liveAgentsRead before calling harnessFor or sessionFor.
var (
	liveAgents     map[string]bool
	agentSessions  map[string]string
	agentPanes     map[string]string
	agentsReadAt   time.Time
	liveAgentsRead bool
)

// ensureAgents reads `herdr agent list` once per run.
func ensureAgents() {
	if !liveAgentsRead {
		agentsReadAt = time.Now()
		liveAgents, agentSessions, agentPanes = loadLiveAgents()
		liveAgentsRead = true
	}
}

// forgetAgents makes the next lookup read the agents and the lineage records
// again, for a run whose model calls outlive what it read at the start.
func forgetAgents() {
	liveAgentsRead, lineageRecords = false, nil
}

// sessionFor is the Claude session id (a UUID) of the workspace's claude
// agent, the one with the latest state change when there are several; ""
// when it has none or herdr could not be read.
func sessionFor(wsID string) string {
	ensureAgents()
	return agentSessions[wsID]
}

// shortSession is the first 8 characters of a session id: enough to name it
// ("read session 4f2a9c1e" resolves through projects/*/4f2a9c1e*.jsonl).
func shortSession(id string) string { return cutRunes(id, 8) }

// harnessFor is the worker name and task ref of the lineage record whose
// agent sits in the workspace wsID (or, for a record that does not name a
// workspace, whose agent.worktree is dir); both "" when no record matches
// (the tokens are then cleared on publish). A coordinator may share the
// workspace with its workers (its tab lives in the task's initial
// worktree), so with several matches the pick is deterministic: workers
// (wk_ handles) beat coordinators, the most recently launched wins, and
// the name breaks a timestamp tie. Legacy records without a generated
// handle count as workers.
func harnessFor(wsID, dir string) (name, ref string) {
	if lineageRecords == nil {
		ensureAgents()
		lineageRecords = loadLineage()
	}
	if r := pickRecord(func(r lineageRecord) bool {
		return r.workspaceID != "" && r.workspaceID == wsID
	}); r != nil {
		return r.name, r.ref
	}
	if dir == "" {
		return "", ""
	}
	real := realPath(dir)
	if r := pickRecord(func(r lineageRecord) bool {
		return r.workspaceID == "" && r.worktree != "" && r.worktree == real
	}); r != nil {
		return r.name, r.ref
	}
	return "", ""
}

// pickRecord selects among the records that match: non-coordinators first
// (anything not named co_*), then latest launchedAt, then lowest name.
func pickRecord(match func(lineageRecord) bool) *lineageRecord {
	var best *lineageRecord
	for i := range lineageRecords {
		r := &lineageRecords[i]
		if !match(*r) {
			continue
		}
		if best == nil || betterRecord(*r, *best) {
			best = r
		}
	}
	return best
}

func betterRecord(a, b lineageRecord) bool {
	aco, bco := strings.HasPrefix(a.name, "co_"), strings.HasPrefix(b.name, "co_")
	if aco != bco {
		return !aco
	}
	if a.launchedAt != b.launchedAt {
		return a.launchedAt > b.launchedAt
	}
	return a.name < b.name
}

// loadLiveAgents is the set of names of the agents herdr lists right now
// (unnamed agents add nothing), the session of each workspace's claude agent
// and its status per pane; all nil when herdr did not answer.
func loadLiveAgents() (map[string]bool, map[string]string, map[string]string) {
	out, err := herdrRun("agent", "list")
	if err != nil {
		return nil, nil, nil
	}
	return parseAgentList(out)
}

// herdrAgent is one agent of `herdr agent list`.
type herdrAgent struct {
	Name         string `json:"name"`
	Agent        string `json:"agent"`
	WorkspaceID  string `json:"workspace_id"`
	PaneID       string `json:"pane_id"`
	Status       string `json:"agent_status"`
	AgentSession struct {
		Value string `json:"value"`
	} `json:"agent_session"`
	StateChangeSeq int64 `json:"state_change_seq"`
}

// parseAgentList reads an agent list answer: the live names, per workspace
// the session of its claude agent with the highest state_change_seq, and per
// pane the status of its claude agent, whatever session herdr knows of it.
func parseAgentList(out []byte) (names map[string]bool, sessions, panes map[string]string) {
	var l struct {
		Result struct {
			Agents []herdrAgent `json:"agents"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &l) != nil {
		return nil, nil, nil
	}
	names = map[string]bool{}
	sessions = map[string]string{}
	panes = map[string]string{}
	best := map[string]int64{}
	for _, a := range l.Result.Agents {
		if a.Name != "" {
			names[a.Name] = true
		}
		if a.Agent == "claude" && a.PaneID != "" {
			panes[a.PaneID] = a.Status
		}
		if a.Agent != "claude" || a.WorkspaceID == "" || a.AgentSession.Value == "" {
			continue
		}
		if seq, ok := best[a.WorkspaceID]; !ok || a.StateChangeSeq > seq {
			best[a.WorkspaceID] = a.StateChangeSeq
			sessions[a.WorkspaceID] = a.AgentSession.Value
		}
	}
	return names, sessions, panes
}

// loadLineage reads every top-level lineage record. The glob skips archive/
// and the .lock files by shape. A record naming a workspace whose agent
// herdr no longer lists is stale and skipped (see the file comment).
func loadLineage() []lineageRecord {
	recs := []lineageRecord{}
	paths, _ := filepath.Glob(filepath.Join(lineageDir, "*.json"))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec struct {
			Agent struct {
				Name        string `json:"name"`
				WorkspaceID string `json:"workspace_id"`
				Worktree    string `json:"worktree"`
			} `json:"agent"`
			Task struct {
				Ref string `json:"ref"`
			} `json:"task"`
			State      string `json:"state"`
			LaunchedAt string `json:"launched_at"`
		}
		if json.Unmarshal(data, &rec) != nil {
			continue
		}
		if rec.Agent.WorkspaceID == "" && rec.Agent.Worktree == "" {
			continue
		}
		if rec.Agent.WorkspaceID != "" && liveAgents != nil && !liveAgents[rec.Agent.Name] {
			continue
		}
		if rec.Agent.WorkspaceID == "" && rec.State == "finished" {
			continue
		}
		worktree := ""
		if rec.Agent.Worktree != "" {
			worktree = realPath(rec.Agent.Worktree)
		}
		recs = append(recs, lineageRecord{
			name: rec.Agent.Name, ref: rec.Task.Ref,
			workspaceID: rec.Agent.WorkspaceID, worktree: worktree,
			launchedAt: rec.LaunchedAt,
		})
	}
	return recs
}

var reTaskRefTicket = regexp.MustCompile(`^([A-Z][A-Z0-9]*-[0-9]+)(#|$)`)

// checkoutTicket is the ticket of a checkout: the one its branch names, else
// the one the aswork lineage records for that worktree. A main checkout or a
// detached HEAD never takes a recorded one.
func checkoutTicket(top, branch string) string {
	if t := branchTicket(branch); t != "" {
		return t
	}
	if branch == "" || branch == "main" || branch == "master" {
		return ""
	}
	return lineageTicket(top)
}

// lineageTicket is the ticket of the records whose agent.worktree is dir: an
// unfinished one over a finished one, then the latest launched. Refs that are
// no ticket are ignored. Unlike harnessFor, a finished agent still counts:
// the work it left in the worktree is still that ticket's.
func lineageTicket(dir string) string {
	dir = realPath(dir)
	paths, _ := filepath.Glob(filepath.Join(lineageDir, "*.json"))
	ticket, at, live := "", "", false
	for _, path := range paths {
		var rec struct {
			Agent struct {
				Worktree string `json:"worktree"`
			} `json:"agent"`
			Task struct {
				Kind string `json:"kind"`
				Ref  string `json:"ref"`
			} `json:"task"`
			State      string `json:"state"`
			LaunchedAt string `json:"launched_at"`
		}
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &rec) != nil {
			continue
		}
		if rec.Task.Kind != "ticket" && rec.Task.Kind != "task" {
			continue
		}
		m := reTaskRefTicket.FindStringSubmatch(rec.Task.Ref)
		if m == nil || rec.Agent.Worktree == "" || realPath(rec.Agent.Worktree) != dir {
			continue
		}
		l := rec.State != "finished"
		if ticket == "" || (l && !live) || (l == live && rec.LaunchedAt > at) {
			ticket, at, live = m[1], rec.LaunchedAt, l
		}
	}
	return ticket
}

// realPath resolves symlinks so both sides of a match compare physical paths
// (herdr reports /private/tmp where a record may say /tmp); a path that does
// not resolve is only cleaned.
func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}
