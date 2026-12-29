package main

// --folders: the caches of checkouts no workspace of the TUI may be open on.
// Herdr Desktop's sidebar reads asmeta's caches (tickets, prs.json) by branch,
// and a worktree opened only there gets no herdr event, so it asks for them.

import "strings"

// locateFolder is the checkout dir is in, as a workspace without an id: it
// takes part in the refreshes and is never published. nil outside git.
func locateFolder(dir string) *workspace {
	top := gitOut(dir, "rev-parse", "--show-toplevel")
	if top == "" {
		return nil
	}
	w := &workspace{path: top}
	w.branch = gitOut(top, "branch", "--show-current")
	w.ticket = branchTicket(w.branch)
	return w
}

// runFolders refreshes what is stale of the tickets and PRs of dirs. The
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
	located := append(locateAll(list), ws...)
	changed := refreshLinear(located, false)
	changed = append(changed, refreshPRsFor(located, refreshIfStale)...)
	for _, w := range ws {
		if w.ticket != "" && !linearTicket(w) {
			jiraLoad(w.ticket)
		}
	}
	var ids []string
	for _, id := range uniq(changed) {
		if strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		publishAll(list, ids, false)
		drainQueue()
	}
	return 0
}
