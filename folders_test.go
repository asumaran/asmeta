package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A checkout no workspace is open on gets its PR cached, herdr running or not,
// and a workspace of the TUI whose PR changed in that query is published.
func TestRunFolders(t *testing.T) {
	linearSetup(t)
	t.Setenv("LINEAR_API_KEY", "")
	ghMap(t, "default asumaran\n")
	stubTokens(t, map[string]string{"asumaran": "tokA"})
	folder := gitRepo(t, "me/a", "feat/x")
	open := gitRepo(t, "syftdata/b", "feat/y")
	stub := &ghStub{repos: map[string]map[string]string{
		"me/a":       {"feat/x": prTen},
		"syftdata/b": {"feat/y": prSeven},
	}}
	stubGH(t, stub)

	herdrScript(t, "exit 1")
	if code := runFolders([]string{t.TempDir()}); code != 0 || len(stub.calls) != 0 {
		t.Fatalf("a folder outside git asks for nothing: code=%d calls=%d", code, len(stub.calls))
	}
	if code := runFolders([]string{folder}); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if pr, _, _ := loadSharedPRs().branch("me/a", "feat/x"); pr == nil || pr.Number != 10 {
		t.Fatalf("the folder's PR is cached without herdr: %+v", pr)
	}
	calls := len(stub.calls)
	if runFolders([]string{folder}); len(stub.calls) != calls {
		t.Error("a fresh cache needs no query")
	}

	herdrScript(t, `case "$1 $2" in
"workspace list") echo '{"result":{"workspaces":[{"workspace_id":"w1","label":"b","worktree":{"checkout_path":"`+open+`"}}]}}' ;;
*) echo '{"result":{}}' ;;
esac`)
	runFolders([]string{folder})
	if _, err := os.Stat(filepath.Join(stateDir, "published", "w1.json")); err != nil {
		t.Errorf("the open workspace whose PR changed is published: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "published", ".json")); err == nil {
		t.Error("a folder has no workspace to publish")
	}
}
