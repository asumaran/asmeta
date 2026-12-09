package main

// Jira: the parent, summary, description, status and priority of a ticket,
// from the stacks of the asdev config (asdevconfig.go). The parent is cached
// forever (a ticket's parent does not change); the summary and the
// description are refreshed after jiraTTL, the status and the priority after
// jiraStateTTL, which is shorter because a ticket moves during the day. One
// plain-text file per ticket in parents/, summaries/, descriptions/ and
// states/ of the state dir.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const jiraTimeout = 8 * time.Second

// jiraClient is the HTTP client used for Jira REST calls. Tests may replace
// its Transport.
var jiraClient = &http.Client{Timeout: jiraTimeout}

// jiraStateTTL is how long a cached status and priority are kept.
var jiraStateTTL int64 = 600

// jiraStacks are the stacks with a Jira site, in config order; none when the
// config is missing or does not parse.
func jiraStacks() []stack {
	all, err := readAsdevStacks(asdevConfigPath("ASDEV_CONFIG"))
	if err != nil {
		return nil
	}
	var out []stack
	for _, s := range all {
		if s.BaseURL != "" {
			out = append(out, s)
		}
	}
	return out
}

// jiraIssue is the issue JSON (parent, summary, description, status,
// priority) from the first
// stack that has the ticket, the stack whose default project matches tried
// first, and that stack's base URL; nil when no stack has it.
func jiraIssue(ticket string) ([]byte, string) {
	project, _, _ := strings.Cut(ticket, "-")
	var preferred, rest []stack
	for _, s := range jiraStacks() {
		if s.DefaultProject == project {
			preferred = append(preferred, s)
		} else {
			rest = append(rest, s)
		}
	}
	for _, s := range append(preferred, rest...) {
		cred, err := resolveCredential(s)
		if err != nil {
			continue
		}
		api := "3"
		if s.Type == "server" {
			api = "2"
		}
		req, err := http.NewRequest("GET", s.BaseURL+"/rest/api/"+api+"/issue/"+ticket+"?fields=parent,summary,description,status,priority", nil)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/json")
		if cred.user != "" {
			req.SetBasicAuth(cred.user, cred.secret)
		} else {
			req.Header.Set("Authorization", "Bearer "+cred.secret)
		}
		resp, err := jiraClient.Do(req)
		if err != nil {
			logf("jira %s returned 000 for %s", s.Name, ticket)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			return body, s.BaseURL
		case http.StatusNotFound: // not in this stack, try the next one
		default:
			logf("jira %s returned %d for %s", s.Name, resp.StatusCode, ticket)
		}
	}
	return nil, ""
}

// jiraFetch fetches the ticket and caches its parent, summary and
// description (the text nodes of the Atlassian Document Format, or the plain
// string a server returns, cut to 1500 characters), its status with the
// status category and its priority (states/), and the browse URL of the
// stack that had it (urls/).
func jiraFetch(ticket string) {
	data, base := jiraIssue(ticket)
	if len(data) == 0 {
		return
	}
	root := parseOrdered(data)
	if root == nil {
		return
	}
	fields := root.get("fields")
	parent := fields.get("parent")
	parentKey := scalarString(parent.get("key"))
	parentType := scalarString(parent.get("fields").get("issuetype").get("name"))
	writeText(filepath.Join(stateDir, "parents", ticket), parentKey+"\t"+parentType)
	writeText(filepath.Join(stateDir, "summaries", ticket), scalarString(fields.get("summary")))
	desc := fields.get("description")
	var text string
	if s, ok := desc.scalar().(string); ok {
		text = s
	} else {
		text = strings.Join(desc.stringsUnder("text"), " ")
	}
	writeText(filepath.Join(stateDir, "descriptions", ticket), cutRunes(text, 1500))
	status := fields.get("status")
	writeText(filepath.Join(stateDir, "states", ticket), strings.Join([]string{
		jiraField(scalarString(status.get("name"))),
		jiraField(scalarString(status.get("statusCategory").get("key"))),
		jiraField(scalarString(fields.get("priority").get("name"))),
	}, "\t"))
	writeText(filepath.Join(stateDir, "urls", ticket), base+"/browse/"+ticket)
}

// jiraField is a value fit for one field of a tab-separated cache line.
func jiraField(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// jiraState is the cached status of a Jira ticket as Jira names it
// ("In progress"), its short code (jiraAbbrev) and its priority ("High");
// all "" for a ticket never fetched. jiraLoad keeps the cache fresh.
func jiraState(ticket string) (code, name, priority string) {
	parts := strings.Split(readText(filepath.Join(stateDir, "states", ticket)), "\t")
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	name = strings.TrimSpace(parts[0])
	return jiraAbbrev(name, strings.TrimSpace(parts[1])), name, strings.TrimSpace(parts[2])
}

// jiraAbbrev is the short code of a Jira status, the same codes Linear's
// states get (linearAbbrev). Status names belong to each site's workflow, so
// only the common ones are read by name; the rest go by the status category,
// which every status has (new, indeterminate, done).
func jiraAbbrev(name, category string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "backlog":
		return "blog"
	case "to do", "todo", "open":
		return "todo"
	case "in progress":
		return "prog"
	case "done", "closed", "resolved":
		return "done"
	}
	switch strings.ToLower(category) {
	case "new":
		return "todo"
	case "indeterminate":
		if strings.Contains(n, "review") {
			return "rev"
		}
		return "prog"
	case "done":
		return "done"
	}
	return ""
}

// jiraURL is the browse URL of a Jira ticket: the one recorded when it was
// fetched (urls/), else the one of the stack whose default project is the
// ticket's (a cache written before urls/ existed); "" when neither is known.
func jiraURL(ticket string) string {
	if u := readText(filepath.Join(stateDir, "urls", ticket)); u != "" {
		return u
	}
	project, _, _ := strings.Cut(ticket, "-")
	for _, s := range jiraStacks() {
		if s.DefaultProject == project {
			return s.BaseURL + "/browse/" + ticket
		}
	}
	return ""
}

func (n *jnode) scalar() any {
	if n == nil || n.isObj || n.isArr {
		return nil
	}
	return n.val
}

// scalarString is jq's `// ""` for a string field.
func scalarString(n *jnode) string {
	switch v := n.scalar().(type) {
	case string:
		return v
	case nil, bool:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// jiraLoad ensures the ticket's parent, summary, description and state are
// cached and fresh, fetching from Jira at most once per call.
func jiraLoad(ticket string) (parent, kind, summary, desc string) {
	parentPath := filepath.Join(stateDir, "parents", ticket)
	summaryPath := filepath.Join(stateDir, "summaries", ticket)
	descPath := filepath.Join(stateDir, "descriptions", ticket)
	_, parentErr := os.Stat(parentPath)
	age, summaryOK := fileAge(summaryPath)
	_, descErr := os.Stat(descPath)
	stateAge, stateOK := fileAge(filepath.Join(stateDir, "states", ticket))
	if parentErr != nil || !summaryOK || age >= jiraTTL || descErr != nil || !stateOK || stateAge >= jiraStateTTL {
		jiraFetch(ticket)
	}
	parent, kind, _ = strings.Cut(readText(parentPath), "\t")
	return strings.TrimSpace(parent), strings.TrimSpace(kind), readText(summaryPath), readText(descPath)
}
