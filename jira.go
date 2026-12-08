package main

// Jira: the parent, summary and description of a ticket, from the stacks of
// the asdev config (asdevconfig.go). The parent is cached forever (a ticket's
// parent does not change); the summary and the description are refreshed
// after jiraTTL. One plain-text file per ticket in parents/, summaries/ and
// descriptions/ of the state dir.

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

// jiraIssue is the issue JSON (parent, summary, description) from the first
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
		req, err := http.NewRequest("GET", s.BaseURL+"/rest/api/"+api+"/issue/"+ticket+"?fields=parent,summary,description", nil)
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
// string a server returns, cut to 1500 characters), and the browse URL of the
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
	writeText(filepath.Join(stateDir, "urls", ticket), base+"/browse/"+ticket)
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

// jiraLoad ensures the ticket's parent, summary and description are cached
// and fresh, fetching from Jira at most once per call.
func jiraLoad(ticket string) (parent, kind, summary, desc string) {
	parentPath := filepath.Join(stateDir, "parents", ticket)
	summaryPath := filepath.Join(stateDir, "summaries", ticket)
	descPath := filepath.Join(stateDir, "descriptions", ticket)
	_, parentErr := os.Stat(parentPath)
	age, summaryOK := fileAge(summaryPath)
	_, descErr := os.Stat(descPath)
	if parentErr != nil || !summaryOK || age >= jiraTTL || descErr != nil {
		jiraFetch(ticket)
	}
	parent, kind, _ = strings.Cut(readText(parentPath), "\t")
	return strings.TrimSpace(parent), strings.TrimSpace(kind), readText(summaryPath), readText(descPath)
}
