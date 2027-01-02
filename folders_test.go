package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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

// linkedWorktree adds a linked worktree of repo on a new branch and returns
// its path as git prints it, which is what names its record.
func linkedWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wt")
	for _, args := range [][]string{
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init"},
		{"worktree", "add", "-q", "-b", branch, dir},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return gitOut(dir, "rev-parse", "--show-toplevel")
}

// folderSetup is a repo with a linked worktree on feat/x, whose PR GitHub
// knows, a herdr that does not answer and a model that says answer().
func folderSetup(t *testing.T, answer func() string) (repo, tree string, calls *int) {
	t.Helper()
	linearSetup(t)
	t.Setenv("LINEAR_API_KEY", "")
	t.Setenv("ASMETA_LANG", "")
	t.Setenv("ASMETA_LANG_MAP", filepath.Join(t.TempDir(), "none"))
	ghMap(t, "default asumaran\n")
	stubTokens(t, map[string]string{"asumaran": "tokA"})
	stubGH(t, &ghStub{repos: map[string]map[string]string{"me/a": {"feat/x": prTen}}})
	herdrScript(t, "exit 1")
	oldDir, oldRecords := lineageDir, lineageRecords
	lineageDir, lineageRecords = t.TempDir(), nil
	oldAsk, oldHomes := askModel, claudeHomes
	calls = new(int)
	askModel = func(string) string { *calls++; return answer() }
	claudeHomes = func() []string { return nil }
	t.Cleanup(func() {
		releaseLock()
		lineageDir, lineageRecords = oldDir, oldRecords
		askModel, claudeHomes = oldAsk, oldHomes
	})
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repo = gitRepo(t, "me/a", "main")
	return repo, linkedWorktree(t, repo, "feat/x"), calls
}

func readFolder(t *testing.T, top string) (rec folderRecord, ok bool) {
	t.Helper()
	_, err := os.Stat(folderFile(top))
	readJSONFile(folderFile(top), &rec)
	return rec, err == nil
}

func tagged() string { return "<descriptor>Una cosa corta</descriptor>" }

func TestFolderDescriptor(t *testing.T) {
	repo, tree, calls := folderSetup(t, tagged)
	sub := filepath.Join(tree, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	runFolders([]string{tree, sub, repo})
	runFolders([]string{tree})
	if *calls != 1 {
		t.Errorf("one key is generated once: %d calls", *calls)
	}
	// The contract, spelled out: another repo reads this file.
	sum := sha256.Sum256([]byte(tree))
	data, err := os.ReadFile(filepath.Join(stateDir, "folders", fmt.Sprintf("%x.json", sum)))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"path":%q,"branch":"feat/x","desc":"Una cosa corta","ticket":""}`, tree)
	if string(data) != want {
		t.Errorf("record = %s, want %s", data, want)
	}
	files, _ := os.ReadDir(filepath.Join(stateDir, "folders"))
	if len(files) != 1 {
		t.Errorf("a main checkout gets no record: %d files", len(files))
	}

	// Already cached (the TUI made it, say): written with no model call.
	os.Remove(folderFile(tree))
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec.Desc != "Una cosa corta" || *calls != 1 {
		t.Errorf("the cached descriptor is reused: %+v, %d calls", rec, *calls)
	}
}

func TestFolderDescriptorTicket(t *testing.T) {
	repo, _, _ := folderSetup(t, tagged)
	tree := linkedWorktree(t, repo, "syf2-12-thing")
	for _, dir := range []string{"parents", "descriptions", "states"} {
		writeText(filepath.Join(stateDir, dir, "SYF2-12"), "")
	}
	writeText(filepath.Join(stateDir, "summaries", "SYF2-12"), "The ticket's title")
	oldTTL, oldStateTTL := jiraTTL, jiraStateTTL
	jiraTTL, jiraStateTTL = 600, 600
	t.Cleanup(func() { jiraTTL, jiraStateTTL = oldTTL, oldStateTTL })
	ask, prompt := askModel, ""
	askModel = func(p string) string { prompt = p; return ask(p) }
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec.Ticket != "SYF2-12" || rec.Desc != "Una cosa corta" {
		t.Errorf("record = %+v", rec)
	}
	if !strings.Contains(prompt, "The ticket's title") {
		t.Errorf("the ticket's title is in the prompt:\n%s", prompt)
	}
}

// While another process generates, nothing is generated nor written.
func TestFolderDescriptorLockTaken(t *testing.T) {
	_, tree, calls := folderSetup(t, tagged)
	other, err := os.OpenFile(filepath.Join(stateDir, "ai.flock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	runFolders([]string{tree})
	if _, ok := readFolder(t, tree); ok || *calls != 0 {
		t.Errorf("record written = %v, calls = %d", ok, *calls)
	}
	old := folderRecord{Path: tree, Branch: "feat/old", Desc: "Lo de antes"}
	writeJSONFile(folderFile(tree), old)
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec != old || *calls != 0 {
		t.Errorf("the record is left alone: %+v, calls = %d", rec, *calls)
	}
	syscall.Flock(int(other.Fd()), syscall.LOCK_UN)
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec.Desc != "Una cosa corta" {
		t.Errorf("the next run generates it: %+v", rec)
	}
}

func TestFolderDescriptorFailure(t *testing.T) {
	_, tree, calls := folderSetup(t, func() string { return "no tag" })
	runFolders([]string{tree})
	if rec, ok := readFolder(t, tree); !ok || rec.Desc != "" || rec.Branch != "feat/x" {
		t.Errorf("a failure with nothing before leaves an empty one: %+v %v", rec, ok)
	}
	made := *calls
	old := folderRecord{Path: tree, Branch: "feat/x", Desc: "Lo de antes"}
	writeJSONFile(folderFile(tree), old)
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec != old || *calls != made {
		t.Errorf("same branch: the previous one stays, in its cooldown: %+v, %d calls", rec, *calls-made)
	}
	old.Branch = "feat/old"
	writeJSONFile(folderFile(tree), old)
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec.Desc != "" || rec.Branch != "feat/x" {
		t.Errorf("another branch's descriptor goes: %+v", rec)
	}
}

// A folder open in the TUI shares its descriptor: the lineage record that
// names the workspace gives both the same task title, so the same key. The
// workspace a hook queued meanwhile is drained at the end.
func TestFolderDescriptorSharedWithWorkspace(t *testing.T) {
	_, tree, calls := folderSetup(t, tagged)
	list := `{"result":{"workspaces":[{"workspace_id":"w1","label":"b","worktree":{"checkout_path":"` + tree + `","is_linked_worktree":true}}]}}`
	herdrScript(t, `case "$1 $2" in
"workspace list") echo '`+list+`' ;;
"agent list") echo '{"result":{"agents":[{"name":"wk_1","agent":"claude","workspace_id":"w1"}]}}' ;;
*) echo '{"result":{}}' ;;
esac`)
	writeText(filepath.Join(lineageDir, "wk_1.json"),
		`{"agent":{"name":"wk_1","workspace_id":"w1","worktree":"`+tree+`"},"task":{"ref":"KEY-1#a"},"launched_at":"2026-12-31T10:00:00Z"}`)
	liveAgentsRead = false
	oldWork := workDir
	workDir = t.TempDir()
	t.Cleanup(func() { workDir = oldWork })
	writeText(filepath.Join(workDir, "KEY-1", "TASK.md"), "---\nkey: KEY-1\ntitle: \"The task's own title\"\n---")
	ask := askModel
	prompt := ""
	askModel = func(p string) string {
		prompt = p
		enqueue("w1")
		return ask(p)
	}
	runFolders([]string{tree})
	if !strings.Contains(prompt, "The task's own title") {
		t.Errorf("the task title is in the prompt:\n%s", prompt)
	}
	if *calls != 1 {
		t.Errorf("folder and workspace share one call: %d", *calls)
	}
	if id, ok := nextQueued(); ok {
		t.Errorf("%s is still queued", id)
	}
	var tokens map[string]string
	readJSONFile(publishedCache("w1"), &tokens)
	if tokens["desc"] != "Una cosa corta" {
		t.Errorf("the queued workspace is published with it: %v", tokens)
	}
	if rec, _ := readFolder(t, tree); rec.Desc != "Una cosa corta" {
		t.Errorf("the folder has its record: %+v", rec)
	}
}

// The PR of the deliverable the lineage names is found for a folder too, by
// the repo's main checkout, with no workspace to say which one that is.
func TestFolderDescriptorDeliverablePR(t *testing.T) {
	repo, _, _ := folderSetup(t, tagged)
	tree := linkedWorktree(t, repo, "task-branch")
	oldWork := workDir
	workDir = t.TempDir()
	t.Cleanup(func() { workDir = oldWork })
	writeText(filepath.Join(workDir, "KEY-1", "TASK.md"),
		"---\nkey: KEY-1\ndeliverables:\n  - id: a\n    repo: "+repo+"\n    branch: feat/x\n    pr: none\n---")
	writeText(filepath.Join(lineageDir, "wk_1.json"),
		`{"agent":{"name":"wk_1","worktree":"`+tree+`"},"task":{"ref":"KEY-1#a"}}`)
	ask, prompt := askModel, ""
	askModel = func(p string) string { prompt = p; return ask(p) }
	runFolders([]string{tree})
	if !strings.Contains(prompt, "PR title: feat: x") {
		t.Errorf("the deliverable's PR is in the prompt:\n%s", prompt)
	}
}

// A checkout that changes branch while the model answers keeps the record a
// later run wrote.
func TestFolderDescriptorBranchSwitched(t *testing.T) {
	_, tree, _ := folderSetup(t, tagged)
	newer := folderRecord{Path: tree, Branch: "feat/z", Desc: "La rama nueva"}
	askModel = func(string) string {
		if out, err := exec.Command("git", "-C", tree, "checkout", "-q", "-b", "feat/z").CombinedOutput(); err != nil {
			t.Fatalf("git checkout: %v %s", err, out)
		}
		writeJSONFile(folderFile(tree), newer)
		return tagged()
	}
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec != newer {
		t.Errorf("record = %+v", rec)
	}
}

// Nothing to sum up: an empty record, or the branch's previous descriptor
// with the ticket of now.
func TestFolderDescriptorNoKey(t *testing.T) {
	repo, _, calls := folderSetup(t, tagged)
	tree := linkedWorktree(t, repo, "plain")
	runFolders([]string{tree})
	if rec, ok := readFolder(t, tree); !ok || rec != (folderRecord{Path: tree, Branch: "plain"}) {
		t.Errorf("record = %+v %v", rec, ok)
	}
	writeJSONFile(folderFile(tree), folderRecord{Path: tree, Branch: "plain", Desc: "Lo de antes", Ticket: "OLD-1"})
	runFolders([]string{tree})
	if rec, _ := readFolder(t, tree); rec != (folderRecord{Path: tree, Branch: "plain", Desc: "Lo de antes"}) {
		t.Errorf("record = %+v", rec)
	}
	if *calls != 0 {
		t.Errorf("%d calls", *calls)
	}
}

// Without herdr nothing can be published: what the hooks queued stays.
func TestFoldersKeepQueueWithoutHerdr(t *testing.T) {
	_, tree, _ := folderSetup(t, tagged)
	enqueue("w1")
	enqueue("w2")
	runFolders([]string{tree})
	left, _ := os.ReadDir(filepath.Join(stateDir, "queue"))
	if len(left) != 2 {
		t.Errorf("%d workspaces queued, want 2", len(left))
	}
}

// On a machine with no herdr at all, not just one that does not answer.
func TestFoldersWithoutHerdrInstalled(t *testing.T) {
	_, tree, calls := folderSetup(t, tagged)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", "")
	t.Setenv("PATH", bin)
	if list, err := workspaceList(); err == nil || len(list.Result.Workspaces) != 0 {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if code := runFolders([]string{tree}); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if rec, ok := readFolder(t, tree); !ok || rec.Desc != "Una cosa corta" || *calls != 1 {
		t.Errorf("record = %+v %v, %d calls", rec, ok, *calls)
	}
}
