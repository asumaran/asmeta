package main

// --folders: the caches of checkouts no workspace of the TUI may be open on.
// Herdr Desktop's sidebar reads asmeta's caches (tickets, prs.json),
// and a worktree opened only there gets no herdr event, so it asks for them.
// It also reads the descriptor of each linked worktree from
// folders/<sha256 of the checkout's path>.json (folderRecord).

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
)

// folderRecord is what folders/<hex>.json holds. Desc is about Branch: a
// reader ignores it once the checkout is on another one.
type folderRecord struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Desc   string `json:"desc"`
	Ticket string `json:"ticket"`
}

// folderFile is where the record of the checkout at top lives. top is what
// `git rev-parse --show-toplevel` prints: readers hash the same bytes.
func folderFile(top string) string {
	sum := sha256.Sum256([]byte(top))
	return filepath.Join(stateDir, "folders", hex.EncodeToString(sum[:])+".json")
}

// locateFolder is the checkout dir is in, as a workspace without an id: it
// takes part in the refreshes and is never published. nil outside git.
func locateFolder(dir string) *workspace {
	top := gitOut(dir, "rev-parse", "--show-toplevel")
	if top == "" {
		return nil
	}
	w := &workspace{path: top}
	w.branch = gitOut(top, "branch", "--show-current")
	w.ticket = checkoutTicket(top, w.branch)
	w.linked = linkedCheckout(top)
	w.repoRoot = filepath.Dir(commonDir(top))
	return w
}

// adoptWorkspace gives a folder the id and repo root of the workspace open on
// it, if any. A lineage record names its workspace, not only its checkout:
// with the id, the task title and the deliverable's PR, and so the
// descriptor, are the same on both sides.
func adoptWorkspace(w *workspace, open []*workspace) {
	for _, o := range open {
		if samePath(o.path, w.path) {
			w.id, w.repoRoot = o.id, o.repoRoot
			return
		}
	}
}

// describeFolder writes the record of a linked worktree, generating its
// descriptor when it is not cached. It writes nothing while another process
// generates, or when the checkout left the branch meanwhile: a run started
// since may have written the right record already. The next run tries again.
// An empty descriptor never replaces one of the same branch.
func describeFolder(w *workspace) {
	moved := func() bool { return gitOut(w.path, "branch", "--show-current") != w.branch }
	if !w.linked || moved() {
		return
	}
	p := planAI(w)
	if p.key != "" && !aiCached(p.key) && !aiCooling(p.key) {
		if !takeLock() {
			return
		}
		// The process that held the lock until now may have answered it.
		if !aiCached(p.key) && !aiCooling(p.key) {
			generate(w, p)
		}
		releaseLock()
		if moved() {
			return
		}
	}
	rec := folderRecord{Path: w.path, Branch: w.branch, Ticket: w.ticket}
	if p.key != "" && aiCached(p.key) {
		rec.Desc = readText(aiCache(p.key))
	}
	file := folderFile(w.path)
	if rec.Desc == "" {
		var old folderRecord
		readJSONFile(file, &old)
		if old.Desc != "" && old.Branch == w.branch {
			rec.Desc = old.Desc
		}
	}
	writeJSONFile(file, rec)
}

// runFolders refreshes what is stale of the tickets and PRs of dirs, then
// writes the descriptor of the linked worktrees among them. The
// workspaces of the TUI, when it runs, join the same PR query: one that
// changed is published here, since its next refresh would find the cache
// already up to date and nothing to tell.
func runFolders(dirs []string) int {
	var ws []*workspace
	for _, dir := range dirs {
		if w := locateFolder(dir); w != nil {
			ws = append(ws, w)
		}
	}
	if len(ws) == 0 {
		return 0
	}
	list, err := workspaceList()
	if err != nil {
		logf("herdr workspace list failed; refreshing the folders alone")
		list = wsList{panes: &paneCache{}}
	}
	open := locateAll(list)
	for _, w := range ws {
		adoptWorkspace(w, open)
		_, w.harnessRef = harnessFor(w.id, w.path)
	}
	located := append(open, ws...)
	changed := refreshLinear(located, false)
	changed = append(changed, refreshPRsFor(located, refreshIfStale)...)
	var ids []string
	for _, id := range uniq(changed) {
		if strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		publishAll(list, ids, false)
	}
	prs := loadSharedPRs()
	// Every ticket first: the model calls below may take minutes.
	for _, w := range ws {
		resolveWork(w, prs)
	}
	for _, w := range ws {
		describeFolder(w)
	}
	// Always: a hook that found the lock taken left its workspace queued. Its
	// agent may have started after this run read the agents.
	forgetAgents()
	drainQueue()
	return 0
}
