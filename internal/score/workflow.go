package score

import (
	"bytes"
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
	var doc any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if m, ok := doc.(map[string]any); ok {
		wfSecret := mentionsSecret(m["env"])
		if jobs, ok := m["jobs"].(map[string]any); ok {
			for _, j := range jobs {
				if job, ok := j.(map[string]any); ok {
					if steps, ok := job["steps"].([]any); ok {
						job["steps"] = normaliseSteps(steps, wfSecret || mentionsSecret(job["env"]))
					}
				}
			}
		}
	}
	return doc, nil
}

func normaliseSteps(steps []any, scopeSecret bool) []any {
	out := []any{}
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			out = append(out, s)
			continue
		}
		if isPlainRunStep(step) {
			continue
		}
		delete(step, "name")
		// A changed run body is test-code risk unless a secret is in scope to exfiltrate.
		if run, ok := step["run"].(string); ok && !scopeSecret && !strings.Contains(run, "${{") &&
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
