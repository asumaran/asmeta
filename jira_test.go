package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestJiraLoadCloudAndServerAndNoDoubleFetch(t *testing.T) {
	var cloudHits, serverHits atomic.Int32
	oldClient := jiraClient
	jiraClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "cloud.example":
				cloudHits.Add(1)
				if r.URL.Path == "/rest/api/3/issue/ESHOP-10" {
					return jsonResponse(http.StatusOK, `{"fields":{"summary":"Cloud summary","parent":{"key":"ESHOP-1","fields":{"issuetype":{"name":"Story"}}},"description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello"},{"type":"text","text":"ADF"}]}]},"status":{"name":"Validating","statusCategory":{"key":"indeterminate"}},"priority":{"name":"High"}}}`), nil
				}
				return jsonResponse(http.StatusNotFound, `{}`), nil
			case "srv.example":
				serverHits.Add(1)
				if r.URL.Path == "/rest/api/2/issue/SRV-20" {
					return jsonResponse(http.StatusOK, `{"fields":{"summary":"Server summary","parent":{"key":"SRV-1","fields":{"issuetype":{"name":"Epic"}}},"description":"Plain text desc"}}`), nil
				}
				return jsonResponse(http.StatusNotFound, `{}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{}`), nil
			}
		}),
	}
	t.Cleanup(func() { jiraClient = oldClient })

	root := t.TempDir()
	oldState, oldTTL := stateDir, jiraTTL
	stateDir, jiraTTL = filepath.Join(root, "state"), 3600
	t.Cleanup(func() { stateDir, jiraTTL = oldState, oldTTL })

	cfg := "---\nstacks:\n  cloud:\n    jira:\n      base_url: https://cloud.example\n      email: u@example.com\n      api_token_env: TEST_JIRA_CLOUD\n      default_project: ESHOP\n  srv:\n    jira:\n      type: server\n      base_url: https://srv.example\n      username: u\n      api_token_env: TEST_JIRA_SRV\n      default_project: SRV\n---\n"
	cfgPath := filepath.Join(root, "asdev.local.md")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASDEV_CONFIG", cfgPath)
	t.Setenv("TEST_JIRA_CLOUD", "secret-cloud")
	t.Setenv("TEST_JIRA_SRV", "secret-srv")

	// Cloud ticket hits preferred stack first and caches parent, summary, ADF description.
	parent, kind, summary, desc := jiraLoad("ESHOP-10")
	if parent != "ESHOP-1" || kind != "Story" || summary != "Cloud summary" || desc != "Hello ADF" {
		t.Fatalf("cloud = (%q, %q, %q, %q)", parent, kind, summary, desc)
	}
	if cloudHits.Load() != 1 || serverHits.Load() != 0 {
		t.Errorf("preferred stack only: cloud=%d server=%d", cloudHits.Load(), serverHits.Load())
	}
	if got := jiraURL("ESHOP-10"); got != "https://cloud.example/browse/ESHOP-10" {
		t.Errorf("the browse URL of the stack that had it: %q", got)
	}
	if got := jiraURL("ESHOP-11"); got != "https://cloud.example/browse/ESHOP-11" {
		t.Errorf("never fetched: the stack whose default project matches: %q", got)
	}
	if got := jiraURL("NOPE-1"); got != "" {
		t.Errorf("no stack knows it: %q", got)
	}
	if code, name, prio := jiraState("ESHOP-10"); code != "prog" || name != "Validating" || prio != "High" {
		t.Errorf("state = (%q, %q, %q)", code, name, prio)
	}
	// Cached call hits neither server.
	jiraLoad("ESHOP-10")
	if cloudHits.Load() != 1 {
		t.Errorf("cached ticket should not re-fetch: cloud=%d", cloudHits.Load())
	}
	// A state older than its TTL is asked again, the summary still fresh.
	oldStateTTL := jiraStateTTL
	jiraStateTTL = 0
	jiraLoad("ESHOP-10")
	jiraStateTTL = oldStateTTL
	if cloudHits.Load() != 2 {
		t.Errorf("stale state should re-fetch once: cloud=%d", cloudHits.Load())
	}
	cloudHits.Store(1)

	// Server ticket hits API v2 and reads plain-text description.
	parent, kind, summary, desc = jiraLoad("SRV-20")
	if parent != "SRV-1" || kind != "Epic" || summary != "Server summary" || desc != "Plain text desc" {
		t.Fatalf("server = (%q, %q, %q, %q)", parent, kind, summary, desc)
	}
	if serverHits.Load() != 1 {
		t.Errorf("server hits = %d, want 1", serverHits.Load())
	}
	// A ticket whose answer carries no status nor priority has no state.
	if code, name, prio := jiraState("SRV-20"); code != "" || name != "" || prio != "" {
		t.Errorf("no state = (%q, %q, %q)", code, name, prio)
	}

	// Missing ticket (e.g. Linear) must fetch each stack at most once per jiraLoad.
	beforeCloud, beforeServer := cloudHits.Load(), serverHits.Load()
	parent, kind, summary, desc = jiraLoad("LIN-99")
	if parent != "" || kind != "" || summary != "" || desc != "" {
		t.Errorf("missing ticket = (%q, %q, %q, %q)", parent, kind, summary, desc)
	}
	if cloudHits.Load()-beforeCloud != 1 || serverHits.Load()-beforeServer != 1 {
		t.Errorf("missing ticket fetched more than once: cloud=%d server=%d",
			cloudHits.Load()-beforeCloud, serverHits.Load()-beforeServer)
	}
}

func TestJiraAbbrev(t *testing.T) {
	for _, c := range []struct{ name, category, want string }{
		{"To Do", "new", "todo"},
		{"Open", "new", "todo"},
		{"Backlog", "new", "blog"},
		{"QA OK", "new", "todo"},
		{"In progress", "indeterminate", "prog"},
		{"Validating", "indeterminate", "prog"},
		{"Code Review", "indeterminate", "rev"},
		{"Closed", "done", "done"},
		{"Released", "done", "done"},
		{"Whatever", "", ""},
		{"", "", ""},
	} {
		if got := jiraAbbrev(c.name, c.category); got != c.want {
			t.Errorf("jiraAbbrev(%q, %q) = %q, want %q", c.name, c.category, got, c.want)
		}
	}
}
