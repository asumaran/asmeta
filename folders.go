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
	return w
}

// describeFolder writes the record of a linked worktree, generating its
// descriptor when it is not cached. It writes nothing while another process
// generates (the next run tries again), and an empty descriptor never
// replaces one of the same branch.
func describeFolder(w *workspace) {
	if !w.linked {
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
			return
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
	for _, w := range ws {
		// A lineage record names its workspace, not only its checkout: with the
		// id of the one open here, the task title, and so the descriptor, are
		// the same on both sides.
		for _, o := range open {
			if o.path != "" && realPath(o.path) == realPath(w.path) {
				w.id = o.id
				break
			}
		}
		resolveWork(w, prs)
		describeFolder(w)
	}
	// Always: a hook that found the lock taken left its workspace queued.
	drainQueue()
	return 0
}
