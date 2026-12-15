package score

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var workflowPath = regexp.MustCompile(`^\.github/workflows/[^/]+\.ya?ml$`)

const riskGateMarker = "bearingsoftware/risk-gate"

// WorkflowMinorCandidate reports whether a changed file is eligible to be compared for a minor
// workflow edit; the content comparison is WorkflowMinorOnly.
func WorkflowMinorCandidate(f File) bool {
	return workflowPath.MatchString(f.Path) && f.Status == "modified" && f.PreviousPath == ""
}

// WorkflowMinorOnly reports whether base and head differ only in plain run steps and the mise
// version pin. Anything unparsable or unexpected returns false.
func WorkflowMinorOnly(base, head []byte) (bool, string) {
	if bytes.Contains(base, []byte(riskGateMarker)) || bytes.Contains(head, []byte(riskGateMarker)) {
		return false, "risk-gate caller workflow"
	}
	b, err := normaliseWorkflow(base)
	if err != nil {
		return false, "base does not parse"
	}
	h, err := normaliseWorkflow(head)
	if err != nil {
		return false, "head does not parse"
	}
	if !reflect.DeepEqual(b, h) {
		return false, "change beyond plain run steps and mise version"
	}
	return true, "plain run steps / mise version only"
}

func normaliseWorkflow(data []byte) (any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("not exactly one yaml document")
	}
	if m, ok := doc.(map[string]any); ok {
		wfSensitive := envSensitive(m["env"]) || grantsWrite(m["permissions"])
		if jobs, ok := m["jobs"].(map[string]any); ok {
			for _, j := range jobs {
				if job, ok := j.(map[string]any); ok {
					if steps, ok := job["steps"].([]any); ok {
						job["steps"] = normaliseSteps(steps, wfSensitive || jobSensitive(job, m["permissions"] != nil))
					}
				}
			}
		}
	}
	return doc, nil
}

func normaliseSteps(steps []any, sensitive bool) []any {
	out := []any{}
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			out = append(out, s)
			continue
		}
		if !sensitive && isPlainRunStep(step) {
			continue
		}
		delete(step, "name")
		// A changed run body is test-code risk unless a secret is in scope to exfiltrate.
		if run, ok := step["run"].(string); ok && !sensitive && !strings.Contains(run, "${{") &&
			!mentionsSecret(step["env"]) && !mentionsSecret(step["with"]) && !passesToken(step["with"]) {
			step["run"] = ""
		}
		if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "jdx/mise-action@") {
			if with, ok := step["with"].(map[string]any); ok {
				delete(with, "version")
				if len(with) == 0 {
					delete(step, "with")
				}
			}
		}
		out = append(out, step)
	}
	return out
}

func isPlainRunStep(step map[string]any) bool {
	run, ok := step["run"].(string)
	if !ok || strings.Contains(run, "${{") {
		return false
	}
	for k, v := range step {
		switch k {
		case "name", "run":
		case "working-directory":
			if wd, ok := v.(string); !ok || strings.Contains(wd, "${{") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func mentionsSecret(v any) bool {
	if v == nil {
		return false
	}
	b, err := yaml.Marshal(v)
	if err != nil {
		return true
	}
	l := strings.ToLower(string(b))
	return secretsWord.MatchString(l) || strings.Contains(l, "github.token")
}

var secretsWord = regexp.MustCompile(`\bsecrets\b`)

func passesToken(with any) bool {
	m, ok := with.(map[string]any)
	if !ok {
		return false
	}
	_, has := m["token"]
	return has
}

// jobSensitive reports a job where run bodies are not free: secrets, dynamic env, write
// permissions, deployment environments, or registry credentials may be in reach.
func jobSensitive(job map[string]any, wfPerms bool) bool {
	explicitPerms := wfPerms || job["permissions"] != nil
	if envSensitive(job["env"]) || grantsWrite(job["permissions"]) {
		return true
	}
	if _, ok := job["environment"]; ok {
		return true
	}
	if _, ok := job["secrets"]; ok {
		return true
	}
	if hasCredentials(job["container"], explicitPerms) {
		return true
	}
	if svcs, ok := job["services"].(map[string]any); ok {
		for _, sv := range svcs {
			if hasCredentials(sv, explicitPerms) {
				return true
			}
		}
	} else if job["services"] != nil {
		return true
	}
	return false
}

// hasCredentials reports registry credentials that keep a job sensitive. The one exemption is the
// runner-side image pull with a read-only job token: it needs explicit permissions with no write
// (callers have already rejected write), a literal or github.actor username and a GITHUB_TOKEN password.
func hasCredentials(v any, explicitPerms bool) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return v != nil
	}
	creds, has := m["credentials"]
	if !has {
		return false
	}
	c, ok := creds.(map[string]any)
	if !ok || !explicitPerms || len(c) != 2 {
		return true
	}
	user, ok1 := c["username"].(string)
	pass, ok2 := c["password"].(string)
	if !ok1 || !ok2 || !(actorExpr.MatchString(user) || !strings.Contains(user, "${{")) {
		return true
	}
	return !tokenExpr.MatchString(pass)
}

var (
	actorExpr = regexp.MustCompile(`^\$\{\{\s*github\.actor\s*\}\}$`)
	tokenExpr = regexp.MustCompile(`^\$\{\{\s*(secrets\.GITHUB_TOKEN|github\.token)\s*\}\}$`)
)

// envSensitive is true for env that mentions a secret, is an expression, or has a non-literal value.
func envSensitive(env any) bool {
	if env == nil {
		return false
	}
	m, ok := env.(map[string]any)
	if !ok || mentionsSecret(env) {
		return true
	}
	for _, v := range m {
		if str, ok := v.(string); ok && !exprsSafe(str) {
			return true
		}
		if _, ok := v.(map[string]any); ok {
			return true
		}
	}
	return false
}

func grantsWrite(perm any) bool {
	switch p := perm.(type) {
	case nil:
		return false
	case string:
		return p == "write-all" || p == "write"
	case map[string]any:
		for _, v := range p {
			if str, ok := v.(string); !ok || str == "write" || str == "write-all" {
				return true
			}
		}
		return false
	}
	return true
}

var (
	exprString = regexp.MustCompile(`'(?:[^']|'')*'`)
	exprIdent  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_-]*`)
	safeCtx    = map[string]bool{"vars": true, "job": true, "runner": true, "matrix": true, "strategy": true, "env": true, "inputs": true, "github": true}
	safeFunc   = map[string]bool{"format": true, "contains": true, "startsWith": true, "endsWith": true, "join": true, "toJSON": true, "fromJSON": true, "hashFiles": true}
)

// exprsSafe reports whether every ${{ }} expression in v uses only allowlisted contexts, each
// followed by a property, and allowlisted functions. Text with no expression is safe.
func exprsSafe(v string) bool {
	rest := v
	for {
		i := strings.Index(rest, "${{")
		if i < 0 {
			return true
		}
		body, end, ok := exprBody(rest[i+3:])
		if !ok || !exprSafe(body) {
			return false
		}
		rest = rest[i+3+end:]
	}
}

// exprBody returns the text up to the first "}}" outside a single-quoted literal (” escapes a
// quote) and the offset just past it. An unterminated quote or expression reports false.
func exprBody(s string) (string, int, bool) {
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			inQuote = !inQuote
		case !inQuote && strings.HasPrefix(s[i:], "}}"):
			return s[:i], i + 2, true
		}
	}
	return "", 0, false
}

func exprSafe(e string) bool {
	e = exprString.ReplaceAllString(e, "''")
	for _, m := range exprIdent.FindAllStringIndex(e, -1) {
		if m[0] > 0 && e[m[0]-1] == '.' {
			continue
		}
		id, after := e[m[0]:m[1]], strings.TrimLeft(e[m[1]:], " \t")
		switch {
		case id == "true" || id == "false" || id == "null":
		case safeFunc[id]:
			if !strings.HasPrefix(after, "(") {
				return false
			}
		case safeCtx[id]:
			if !strings.HasPrefix(after, ".") {
				return false
			}
			name := exprIdent.FindString(after[1:])
			if name == "" || !strings.HasPrefix(after[1:], name) || (id == "github" && name == "token") {
				return false
			}
		default:
			return false
		}
	}
	return true
}
