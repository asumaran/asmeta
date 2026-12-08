package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestRegroupSocketCallAndDisable(t *testing.T) {
	root := t.TempDir()
	// Short path under /tmp so macOS's 104-byte Unix socket sun_path limit is never exceeded.
	sockDir, err := os.MkdirTemp("/tmp", "asmeta-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var reqs []map[string]any
	oldCall := socketCall
	socketCall = func(gotSock string, raw []byte) string {
		if gotSock != sock {
			t.Errorf("sock = %q, want %q", gotSock, sock)
		}
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("invalid request JSON: %v", err)
		}
		reqs = append(reqs, req)
		return `{"result":true}`
	}
	t.Cleanup(func() { socketCall = oldCall })

	wsJSON := `{"result":{"workspaces":[` +
		`{"workspace_id":"main","label":"r","worktree":{"is_linked_worktree":false,"repo_key":"r/.git"}},` +
		`{"workspace_id":"w2","label":"b","tokens":{"ticket":"T-2"},"worktree":{"is_linked_worktree":true,"repo_key":"r/.git"}},` +
		`{"workspace_id":"w1","label":"a","tokens":{"ticket":"T-1"},"worktree":{"is_linked_worktree":true,"repo_key":"r/.git"}}` +
		`]}}`
	bin := filepath.Join(root, "herdr")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' '"+wsJSON+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", bin)
	t.Setenv("HERDR_SOCKET_PATH", sock)

	// Disabled via ASMETA_REGROUP=0: no socket call.
	t.Setenv("ASMETA_REGROUP", "0")
	regroup()
	if len(reqs) != 0 {
		t.Fatalf("ASMETA_REGROUP=0 must not move blocks: %+v", reqs)
	}

	// Enabled: sends workspace.move_block with sorted IDs.
	t.Setenv("ASMETA_REGROUP", "1")
	regroup()
	if len(reqs) != 1 || reqs[0]["method"] != "workspace.move_block" {
		t.Fatalf("unexpected socket requests: %+v", reqs)
	}
	params, _ := reqs[0]["params"].(map[string]any)
	ids, _ := params["workspace_ids"].([]any)
	if len(ids) != 2 || ids[0] != "w1" || ids[1] != "w2" {
		t.Errorf("workspace_ids = %v, want [w1 w2]", ids)
	}
}

func TestKeyOfIgnoresTheTicketState(t *testing.T) {
	a := keyOf(wsEntry{Label: "a", Tokens: map[string]string{"ticket": "SYF2-6837 PROG"}})
	b := keyOf(wsEntry{Label: "b", Tokens: map[string]string{"ticket": "SYF2-640 DONE"}})
	if a.ticketNum != 6837 || *a.ticketProj != "SYF2" || a.groupNum != 6837 {
		t.Errorf("the state code is not part of the key: %+v", a)
	}
	if !b.less(a) {
		t.Error("SYF2-640 sorts before SYF2-6837 whatever their states")
	}
}
