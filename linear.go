package main

// Linear: the title, state, parent, URL and linked PRs of a ticket, read with
// the GraphQL API and a personal API key (LINEAR_API_KEY, which loadSecrets
// brings from ~/.secrets). A ticket is Linear's when the origin org of its
// space belongs to a stack of the asdev config with a `linear:` block; the
// rest stay with Jira. Without the key Linear is off and every ticket goes
// through Jira, as before.
//
// One query per refresh asks every stale ticket (an alias per ticket, the
// keys as variables), and each answer is cached in linear/<KEY>.json of the
// state dir for linearTTL (--force ignores it). The PRs come from the
// ticket's attachments: Linear's GitHub integration attaches every PR that
// names the ticket, so the space shows it even when its branch has no PR.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	linearTimeout = 10 * time.Second
	// linearChunk caps the tickets of one query.
	linearChunk = 50
)

var (
	// linearURL is the GraphQL endpoint; tests point it at a local server.
	linearURL          = "https://api.linear.app/graphql"
	linearClient       = &http.Client{Timeout: linearTimeout}
	linearTTL    int64 = 600
)

// linearIssue is what asmeta keeps of a Linear ticket. Found is false for a
// key Linear does not know (cached too, so it is not asked on every run).
type linearIssue struct {
	Key       string   `json:"key"`
	Found     bool     `json:"found"`
	Title     string   `json:"title,omitempty"`
	URL       string   `json:"url,omitempty"`
	State     string   `json:"state,omitempty"`
	StateType string   `json:"state_type,omitempty"`
	Priority  string   `json:"priority,omitempty"` // Linear's label ("High"); "" for no priority
	Parent    string   `json:"parent,omitempty"`
	PRs       []string `json:"prs,omitempty"`
}

// facts is what a space shows of the issue, to tell which ones changed.
func (li *linearIssue) facts() string {
	if li == nil {
		return ""
	}
	return strings.Join(append([]string{li.Title, li.URL, li.State, li.StateType, li.Priority, li.Parent}, li.PRs...), "\x00")
}

func linearKey() string { return os.Getenv("LINEAR_API_KEY") }

func linearCache(key string) string { return filepath.Join(stateDir, "linear", key+".json") }

// linearOrgsSet memoizes linearOrgs for the run; tests reset it.
var (
	linearOrgsSet    map[string]bool
	linearOrgsLoaded bool
)

// linearOrgs are the GitHub owners, lower-cased, of the stacks with a
// `linear:` block. The shared asdevconfig.go does not read that block in this
// copy, so the config is decoded here with a minimal shape.
func linearOrgs() map[string]bool {
	if linearOrgsLoaded {
		return linearOrgsSet
	}
	linearOrgsLoaded = true
	linearOrgsSet = map[string]bool{}
	data, err := os.ReadFile(asdevConfigPath("ASDEV_CONFIG"))
	if err != nil {
		return linearOrgsSet
	}
	var root struct {
		Stacks map[string]map[string]yaml.Node `yaml:"stacks"`
	}
	if yaml.Unmarshal([]byte(frontMatter(string(data))), &root) != nil {
		return linearOrgsSet
	}
	for _, st := range root.Stacks {
		if _, ok := st["linear"]; !ok {
			continue
		}
		gh, ok := st["github"]
		if !ok {
			continue
		}
		var raw rawGitHub
		if gh.Decode(&raw) != nil {
			continue
		}
		for _, o := range raw.owners() {
			linearOrgsSet[strings.ToLower(o)] = true
		}
	}
	return linearOrgsSet
}

// linearTicket says whether w's ticket is read from Linear: the key is set,
// w has a ticket and a checkout, and its origin org has a Linear stack.
func linearTicket(w *workspace) bool {
	if w.ticket == "" || w.path == "" || linearKey() == "" {
		return false
	}
	owner, _, _ := strings.Cut(strings.ToLower(githubSlug(w.path)), "/")
	return owner != "" && linearOrgs()[owner]
}

// linearLoad is the cached issue of key; nil when it was never fetched or
// Linear does not know it.
func linearLoad(key string) *linearIssue {
	var li linearIssue
	readJSONFile(linearCache(key), &li)
	if !li.Found || li.Key != key {
		return nil
	}
	return &li
}

// linearOf is w's Linear issue from the cache, nil for a ticket that is not
// Linear's or not known; memoized on w.
func linearOf(w *workspace) *linearIssue {
	if !w.linearRead {
		w.linearRead = true
		if linearTicket(w) {
			w.linearIssue = linearLoad(w.ticket)
		}
	}
	return w.linearIssue
}

// linearAbbrev is the short code of a Linear state: by its name for the
// usual ones, else by its type (a started state whose name says review is
// rev). "" for a type Linear does not document.
func linearAbbrev(name, typ string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "triage":
		return "tri"
	case "backlog":
		return "blog"
	case "todo", "to do":
		return "todo"
	case "in progress":
		return "prog"
	case "in review":
		return "rev"
	case "done":
		return "done"
	case "canceled", "cancelled", "duplicate":
		return "canc"
	}
	switch strings.ToLower(typ) {
	case "triage":
		return "tri"
	case "backlog":
		return "blog"
	case "unstarted":
		return "todo"
	case "started":
		if strings.Contains(n, "review") {
			return "rev"
		}
		return "prog"
	case "completed":
		return "done"
	case "canceled":
		return "canc"
	}
	return ""
}

// linearIssueFields are the fields asked of each issue.
const linearIssueFields = "identifier title url priority priorityLabel state { name type } parent { identifier } attachments { nodes { url sourceType } }"

// linearQuery builds one query with an alias per key (iN), every key passed
// as a variable.
func linearQuery(keys []string) (string, map[string]string) {
	vars := map[string]string{}
	var decl, body strings.Builder
	for i, k := range keys {
		vars[fmt.Sprintf("k%d", i)] = k
		fmt.Fprintf(&decl, "$k%d: String!, ", i)
		fmt.Fprintf(&body, "  i%d: issue(id: $k%d) { %s }\n", i, i, linearIssueFields)
	}
	return "query(" + strings.TrimSuffix(decl.String(), ", ") + ") {\n" + body.String() + "}", vars
}

type linearNode struct {
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	// Priority is 0 for none, 1 urgent to 4 low; PriorityLabel its name.
	Priority      int    `json:"priority"`
	PriorityLabel string `json:"priorityLabel"`
	State         *struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Parent *struct {
		Identifier string `json:"identifier"`
	} `json:"parent"`
	Attachments struct {
		Nodes []struct {
			URL        string `json:"url"`
			SourceType string `json:"sourceType"`
		} `json:"nodes"`
	} `json:"attachments"`
}

type linearResponse struct {
	Data   map[string]*linearNode `json:"data"`
	Errors []struct {
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`
}

var reGitHubPR = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/pull/[0-9]+$`)

// issueOf is the cache entry of one answered issue.
func issueOf(key string, n *linearNode) *linearIssue {
	li := &linearIssue{Key: key, Found: true, Title: n.Title, URL: n.URL}
	if n.Priority > 0 {
		li.Priority = n.PriorityLabel
	}
	if n.State != nil {
		li.State, li.StateType = n.State.Name, n.State.Type
	}
	if n.Parent != nil {
		li.Parent = n.Parent.Identifier
	}
	for _, a := range n.Attachments.Nodes {
		u := strings.TrimSuffix(a.URL, "/")
		if reGitHubPR.MatchString(u) && !contains(li.PRs, u) {
			li.PRs = append(li.PRs, u)
		}
	}
	return li
}

// linearPost runs one query.
func linearPost(query string, vars map[string]string) (linearResponse, error) {
	var resp linearResponse
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return resp, err
	}
	req, err := http.NewRequest("POST", linearURL, bytes.NewReader(payload))
	if err != nil {
		return resp, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", linearKey())
	r, err := linearClient.Do(req)
	if err != nil {
		return resp, err
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	if jerr := json.Unmarshal(body, &resp); jerr != nil {
		return resp, fmt.Errorf("linear returned %d", r.StatusCode)
	}
	if r.StatusCode != http.StatusOK && resp.Data == nil {
		msg := ""
		if len(resp.Errors) > 0 {
			msg = ": " + resp.Errors[0].Message
		}
		return resp, fmt.Errorf("linear returned %d%s", r.StatusCode, msg)
	}
	return resp, nil
}

// linearFetch asks Linear for keys and returns what it answered: an entry per
// key it answered for (Found false for a key it does not know); a key missing
// from the result failed and keeps its cache. An unknown key fails its
// non-null field and so the whole answer (data null): the keys the errors
// name are recorded as unknown and the rest asked once more.
func linearFetch(keys []string) map[string]*linearIssue {
	got := map[string]*linearIssue{}
	for start := 0; start < len(keys); start += linearChunk {
		remaining := keys[start:min(start+linearChunk, len(keys))]
		for attempt := 0; attempt < 2 && len(remaining) > 0; attempt++ {
			query, vars := linearQuery(remaining)
			resp, err := linearPost(query, vars)
			if err != nil {
				logf("linear query failed: %v", err)
				return got
			}
			failed := map[string]bool{}
			for _, e := range resp.Errors {
				if len(e.Path) > 0 {
					if alias, ok := e.Path[0].(string); ok {
						failed[alias] = true
					}
				}
			}
			if resp.Data == nil {
				if len(failed) == 0 {
					msg := "no data"
					if len(resp.Errors) > 0 {
						msg = resp.Errors[0].Message
					}
					logf("linear query failed: %s", msg)
					return got
				}
				var rest []string
				for i, k := range remaining {
					if failed[fmt.Sprintf("i%d", i)] {
						got[k] = &linearIssue{Key: k}
					} else {
						rest = append(rest, k)
					}
				}
				remaining = rest
				continue
			}
			for i, k := range remaining {
				alias := fmt.Sprintf("i%d", i)
				if n := resp.Data[alias]; n != nil {
					got[k] = issueOf(k, n)
				} else if failed[alias] {
					got[k] = &linearIssue{Key: k}
				}
			}
			break
		}
	}
	return got
}

// refreshLinear brings the cache of every Linear ticket of ws up to date (a
// ticket older than linearTTL, or every one when forced) and returns the
// spaces whose ticket changed, to publish them again. A no-op without the
// API key.
func refreshLinear(ws []*workspace, forced bool) []string {
	if linearKey() == "" {
		return nil
	}
	idsOf := map[string][]string{}
	var stale []string
	for _, w := range ws {
		if !linearTicket(w) {
			continue
		}
		if _, seen := idsOf[w.ticket]; !seen {
			age, ok := fileAge(linearCache(w.ticket))
			if forced || !ok || age >= linearTTL {
				stale = append(stale, w.ticket)
			}
		}
		idsOf[w.ticket] = append(idsOf[w.ticket], w.id)
	}
	if len(stale) == 0 {
		return nil
	}
	var changed []string
	for key, li := range linearFetch(stale) {
		before := linearLoad(key).facts()
		writeJSONFile(linearCache(key), li)
		after := ""
		if li.Found {
			after = li.facts()
		}
		if after != before {
			changed = append(changed, idsOf[key]...)
		}
	}
	return changed
}
