package main

import (
	"os"
	"testing"
)

func TestCoderBranch(t *testing.T) {
	for branch, want := range map[string]bool{
		"syf2-7176-coder":     true,
		"SYF2-6600-v2-CODER":  true,
		"coder-label-ids":     false,
		"SYF2-7176":           false,
		"claude/syf2-7050-x":  false,
		"syf2-7176-coder-fix": false,
		"":                    false,
	} {
		if got := coderBranch(branch); got != want {
			t.Errorf("coderBranch(%q) = %v, want %v", branch, got, want)
		}
	}
}

func TestCoderToken(t *testing.T) {
	stateDir = t.TempDir()
	// Restored by Setenv's cleanup; unset so the default mark shows.
	t.Setenv("ASMETA_CODER_MARK", "")
	os.Unsetenv("ASMETA_CODER_MARK")
	const robot = "\U000f06a9"

	space := func(linked bool, branch, ticket string, pr *sharedPR) *workspace {
		w := &workspace{id: "w1", label: "wt", path: "/x", linked: linked, branch: branch, ticket: ticket}
		if pr != nil {
			applyPR(w, *pr, "https://github.com/o/r/pull/1")
		}
		return w
	}
	open := func(head string) *sharedPR { return &sharedPR{Number: 1, State: "open", Head: head} }
	merged := func(head string) *sharedPR { return &sharedPR{Number: 1, State: "merged", Head: head} }

	for _, c := range []struct {
		name string
		w    *workspace
		want string
	}{
		{"a local branch showing the Coder's PR", space(true, "SYF2-1", "SYF2-1", open("syf2-1-coder")), robot},
		{"the Coder's branch with no PR", space(true, "syf2-1-coder", "SYF2-1", nil), robot},
		{"the Coder's branch showing a local PR", space(true, "syf2-1-coder", "SYF2-1", open("SYF2-1")), robot},
		{"no ticket", space(true, "x-coder", "", nil), ""},
		{"no ticket, with the Coder's PR", space(true, "x-coder", "", open("x-coder")), ""},
		{"a local branch with its own PR", space(true, "SYF2-1", "SYF2-1", open("SYF2-1")), ""},
		{"a local branch with no PR", space(true, "SYF2-1", "SYF2-1", nil), ""},
		{"a worktree keeps the Coder's merged PR", space(true, "SYF2-1", "SYF2-1", merged("syf2-1-coder")), robot},
		{"a main checkout hides the Coder's merged PR", space(false, "SYF2-1", "SYF2-1", merged("syf2-1-coder")), ""},
		{"a main checkout on the Coder's branch", space(false, "syf2-1-coder", "SYF2-1", merged("syf2-1-coder")), robot},
	} {
		if got := tokensFor(c.w, aiPlan{})["coder"]; got != c.want {
			t.Errorf("%s: coder = %q, want %q", c.name, got, c.want)
		}
	}

	w := space(true, "syf2-1-coder", "SYF2-1", nil)
	for _, v := range []string{"", "bot"} {
		t.Setenv("ASMETA_CODER_MARK", v)
		if got := tokensFor(w, aiPlan{})["coder"]; got != v {
			t.Errorf("ASMETA_CODER_MARK=%q: coder = %q", v, got)
		}
	}
}
