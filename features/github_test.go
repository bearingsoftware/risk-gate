package features_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
)

const (
	repo     = "acme/widgets"
	prNumber = 7
	headSHA  = "1111111111111111111111111111111111111111"
	baseSHA  = "2222222222222222222222222222222222222222"
)

type file struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type checkRun struct {
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Conclusion string `json:"conclusion"`
	Output     struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	} `json:"output"`
}

// github plays the parts of GitHub's REST API that risk-gate calls, and records every write.
type github struct {
	*httptest.Server

	mu                 sync.Mutex
	token              string
	author, authorType string
	title, body        string
	fork               bool
	files              []file
	labels             []string
	failures           []int
	checkRunStatus     int
	labelStatus        int
	requests           int
	writes             []string
	checks             []checkRun
	unexpected         []string
}

func newGitHub(token string) *github {
	g := &github{token: token, labels: []string{}}
	g.Server = httptest.NewServer(g)
	return g
}

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests++
	if r.Header.Get("Authorization") != "Bearer "+g.token {
		g.unexpected = append(g.unexpected, "request without the token: "+r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if len(g.failures) > 0 {
		status := g.failures[0]
		if len(g.failures) > 1 {
			g.failures = g.failures[1:]
		}
		fail(w, status)
		return
	}

	prefix := "/repos/" + repo
	pull := fmt.Sprintf("%s/pulls/%d", prefix, prNumber)
	issue := fmt.Sprintf("%s/issues/%d", prefix, prNumber)
	if g.labelStatus != 0 && r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, issue+"/labels") {
		fail(w, g.labelStatus)
		return
	}
	switch route := r.Method + " " + r.URL.Path; {
	case route == "GET "+pull && strings.Contains(r.Header.Get("Accept"), "diff"):
		_, _ = fmt.Fprintln(w, "diff --git a/x b/x")
	case route == "GET "+pull:
		reply(w, g.pullRequest())
	case route == "GET "+pull+"/files":
		reply(w, g.files)
	case route == "GET "+prefix+"/commits":
		// Enough history that the author is neither new nor short of tenure.
		reply(w, slices.Repeat([]map[string]string{{"sha": baseSHA}}, 20))
	case route == "GET "+prefix+"/pulls":
		reply(w, []any{})
	case route == "GET "+prefix+"/commits/"+headSHA+"/check-runs":
		reply(w, map[string]any{"check_runs": []any{}})
	case route == "POST "+prefix+"/check-runs":
		if g.checkRunStatus != 0 {
			fail(w, g.checkRunStatus)
			return
		}
		var c checkRun
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			g.unexpected = append(g.unexpected, "unreadable check run: "+err.Error())
		}
		g.checks = append(g.checks, c)
		g.writes = append(g.writes, "check run "+c.Name)
		w.WriteHeader(http.StatusCreated)
	case route == "POST "+issue+"/labels":
		var add struct {
			Labels []string `json:"labels"`
		}
		if err := json.NewDecoder(r.Body).Decode(&add); err != nil {
			g.unexpected = append(g.unexpected, "unreadable labels: "+err.Error())
		}
		for _, l := range add.Labels {
			g.writes = append(g.writes, "add label "+l)
			if !slices.Contains(g.labels, l) {
				g.labels = append(g.labels, l)
			}
		}
		reply(w, []any{})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, issue+"/labels/"):
		name := strings.TrimPrefix(r.URL.Path, issue+"/labels/")
		g.writes = append(g.writes, "remove label "+name)
		g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == name })
		reply(w, []any{})
	default:
		g.unexpected = append(g.unexpected, route)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *github) pullRequest() map[string]any {
	headRepo := repo
	if g.fork {
		headRepo = "stranger/widgets"
	}
	labels := []map[string]string{}
	for _, l := range g.labels {
		labels = append(labels, map[string]string{"name": l})
	}
	return map[string]any{
		"number": prNumber, "title": g.title, "body": g.body, "labels": labels,
		"user":          map[string]string{"login": g.author, "type": g.authorType},
		"base":          map[string]any{"ref": "main", "sha": baseSHA, "repo": map[string]string{"full_name": repo}},
		"head":          map[string]any{"ref": "topic", "sha": headSHA, "repo": map[string]string{"full_name": headRepo}},
		"changed_files": len(g.files), "commits": 1,
	}
}

// fail answers with an error. Retry-After keeps the client's retries immediate; a
// 403 carrying it would be retried as a rate limit, so only other statuses have it.
func fail(w http.ResponseWriter, status int) {
	if status != http.StatusForbidden {
		w.Header().Set("Retry-After", "0")
	}
	w.WriteHeader(status)
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
