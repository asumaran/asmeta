package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDrainQueueAndLock(t *testing.T) {
	root := t.TempDir()
	oldState := stateDir
	stateDir = filepath.Join(root, "state")
	t.Cleanup(func() {
		releaseLock()
		stateDir = oldState
	})
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASMETA_LANG", "")
	defer func(f func(string) string) { askModel = f }(askModel)
	defer func(f func() []string) { claudeHomes = f }(claudeHomes)
	claudeHomes = func() []string { return nil }

	// Lock can be acquired once and prevents a second holder until released.
	if !takeLock() {
		t.Fatal("takeLock failed")
	}
	releaseLock()

	repo := gitRepo(t, "me/a", "feat/one")
	callsLog := filepath.Join(root, "herdr.log")
	wsJSON := fmt.Sprintf(`{"result":{"workspaces":[{"workspace_id":"w1","label":"one","worktree":{"checkout_path":%q,"is_linked_worktree":true,"repo_root":%q}}]}}`, repo, repo)
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"workspace list\" ]; then printf '%s\\n' '" + wsJSON + "'; exit 0; fi\n" +
		"if [ \"$1 $2\" = \"agent list\" ]; then echo '{\"result\":{\"agents\":[]}}'; exit 0; fi\n" +
		"echo \"$@\" >> " + callsLog + "\n"
	bin := filepath.Join(root, "herdr")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", bin)
	t.Setenv("HERDR_PLUGIN_STATE_DIR", stateDir)

	// Seed a PR in the shared cache so planAI has a title.
	s := emptySharedPRs()
	u := "https://github.com/me/a/pull/1"
	s.Branches["me/a"] = map[string]sharedBranch{"feat/one": {URL: &u}}
	s.Pulls[u] = sharedPR{Repo: "me/a", Number: 1, Head: "feat/one", State: "open", Title: "feat: first"}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(sharedPRFile()) })

	// First model call switches the branch mid-flight so drainQueue must re-enqueue.
	calls := 0
	askModel = func(_ string) string {
		calls++
		if calls == 1 {
			if out, err := exec.Command("git", "-C", repo, "checkout", "-q", "-b", "feat/two").CombinedOutput(); err != nil {
				t.Fatalf("git checkout: %v %s", err, out)
			}
			// Seed PR for the new branch too.
			u2 := "https://github.com/me/a/pull/2"
			s.Branches["me/a"]["feat/two"] = sharedBranch{URL: &u2}
			s.Pulls[u2] = sharedPR{Repo: "me/a", Number: 2, Head: "feat/two", State: "open", Title: "feat: second"}
			_ = s.save()
			return "<descriptor>Primera rama</descriptor>"
		}
		return "<descriptor>Segunda rama</descriptor>"
	}

	enqueue("w1")
	if id, ok := nextQueued(); !ok || id != "w1" {
		t.Fatalf("nextQueued = %q %v", id, ok)
	}
	drainQueue()
	if calls != 2 {
		t.Fatalf("expected 2 model calls after mid-flight branch switch, got %d", calls)
	}
	if _, ok := nextQueued(); ok {
		t.Error("queue should be empty after drainQueue")
	}
	data, err := os.ReadFile(callsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--token title=Segunda rama") {
		t.Errorf("expected published second descriptor, got:\n%s", data)
	}
}
