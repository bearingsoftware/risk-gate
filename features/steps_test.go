package features_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/bearingsoftware/risk-gate/internal/decision"
)

const tiersFile = `version: 1
default_tier: 1
tiers:
  2:
    paths: ["auth/**"]
  0:
    paths: ["docs/**"]
    bot_authors: ["renovate[bot]"]
    bot_conditions:
      update_type: patch
`

type world struct {
	dir            string
	github         *github
	stdout, stderr string
	exit           int
}

func (w *world) path(name string) string { return filepath.Join(w.dir, name) }

func initScenario(sc *godog.ScenarioContext) {
	w := &world{}
	sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		dir, err := os.MkdirTemp("", "risk-gate-scenario-")
		if err != nil {
			return ctx, err
		}
		*w = world{dir: dir, github: newGitHub(rand.Text())}
		return ctx, os.WriteFile(w.path("tiers.yml"), []byte(tiersFile), 0o600)
	})
	sc.After(func(ctx context.Context, _ *godog.Scenario, failure error) (context.Context, error) {
		w.github.Close()
		var err error
		if len(w.github.unexpected) > 0 {
			err = fmt.Errorf("unexpected requests: %q", w.github.unexpected)
		}
		if failure != nil || err != nil {
			godog.Logf(ctx, "exit %d\nstdout: %s\nstderr: %s\nwrites: %q", w.exit, w.stdout, w.stderr, w.github.writes)
		}
		return ctx, errors.Join(err, os.RemoveAll(w.dir))
	})

	sc.Step(`^a person's pull request that changes "([^"]+)" by (\d+) lines$`, w.personsPullRequest)
	sc.Step(`^a Renovate pull request that moves a dependency from "([^"]+)" to "([^"]+)"$`, w.renovatePullRequest)
	sc.Step(`^the pull request is already labelled "([^"]+)" and "([^"]+)"$`, w.alreadyLabelled)
	sc.Step(`^the pull request comes from a fork$`, w.fromFork)
	sc.Step(`^GitHub answers 500 twice and then keeps answering 403$`, w.githubFails)
	sc.Step(`^GitHub answers (\d+) to every attempt to create a check run$`, w.checkRunsFail)
	sc.Step(`^GitHub answers (\d+) to every label change$`, w.labelsFail)
	sc.Step(`^risk-gate has scored the pull request$`, w.hasScored)

	sc.Step(`^risk-gate scores the pull request$`, w.scores)
	sc.Step(`^risk-gate classifies the pull request with no API key$`, w.classifies)

	sc.Step(`^it succeeds with tier (\d)$`, w.succeedsWithTier)
	sc.Step(`^it succeeds saying "([^"]+)"$`, w.succeedsSaying)
	sc.Step(`^it fails saying "([^"]+)"$`, w.failsSaying)
	sc.Step(`^it logs "([^"]+)"$`, w.logs)
	sc.Step(`^one "([^"]+)" check run for tier (\d) is published on the head commit$`, w.checkRunPublished)
	sc.Step(`^the only tier label on the pull request is "([^"]+)"$`, w.onlyTierLabel)
	sc.Step(`^the label "([^"]+)" is still on the pull request$`, w.stillLabelled)
	sc.Step(`^nothing is written to GitHub$`, w.nothingWritten)
	sc.Step(`^GitHub was asked (\d+) times$`, w.askedTimes)
	sc.Step(`^no tier is reported or published$`, w.noTier)
	sc.Step(`^the decision on disk matches the schema$`, w.decisionMatchesSchema)
	sc.Step(`^the AI record on disk says it was skipped because "([^"]+)"$`, w.aiSkipped)
	sc.Step(`^the only thing written to GitHub is a neutral "([^"]+)" check run$`, w.onlyNeutralCheck)
}

func (w *world) personsPullRequest(path string, lines int) {
	g := w.github
	g.author, g.authorType, g.title = "sam", "User", "feat: tidy the output"
	g.files = []file{{Filename: path, Status: "modified", Additions: lines}}
}

func (w *world) renovatePullRequest(from, to string) {
	g := w.github
	g.author, g.authorType, g.title = "renovate[bot]", "Bot", "chore(deps): update module example.com/lib"
	g.body = fmt.Sprintf("| Package | Change |\n|---|---|\n| example.com/lib | `%s` -> `%s` |\n", from, to)
	g.files = []file{
		{Filename: "go.mod", Status: "modified", Additions: 1, Deletions: 1},
		{Filename: "go.sum", Status: "modified", Additions: 2, Deletions: 2},
	}
}

func (w *world) alreadyLabelled(a, b string) { w.github.labels = []string{a, b} }

func (w *world) fromFork() { w.github.fork = true }

func (w *world) githubFails() { w.github.failures = []int{500, 500, 403} }

func (w *world) checkRunsFail(status int) { w.github.checkRunStatus = status }

func (w *world) labelsFail(status int) { w.github.labelStatus = status }

func (w *world) run(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	// Nothing is inherited, so no real token, key or API address can reach the binary.
	cmd.Env = []string{
		"GITHUB_API_URL=" + w.github.URL,
		"GITHUB_TOKEN=" + w.github.token,
		"GITHUB_EVENT_NAME=pull_request",
		"GITHUB_RUN_ID=42",
		"GITHUB_RUN_ATTEMPT=1",
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if ctx.Err() != nil || (err != nil && !errors.As(err, &exit)) {
		return fmt.Errorf("running risk-gate: %w", errors.Join(ctx.Err(), err))
	}
	w.stdout, w.stderr, w.exit = out.String(), errOut.String(), cmd.ProcessState.ExitCode()
	return nil
}

func (w *world) scores(ctx context.Context) error {
	return w.run(ctx, "score", "--repo", repo, "--pr", fmt.Sprint(prNumber), "--weights-version", "2",
		"--tiers", w.path("tiers.yml"), "--out", w.path("decision.json"), "--publish", "--label")
}

func (w *world) hasScored(ctx context.Context) error {
	if err := w.scores(ctx); err != nil {
		return err
	}
	if w.exit != 0 {
		return fmt.Errorf("scoring exited %d: %s", w.exit, w.stderr)
	}
	// Only what classify writes is of interest afterwards.
	w.github.writes, w.github.checks = nil, nil
	return nil
}

func (w *world) classifies(ctx context.Context) error {
	return w.run(ctx, "classify", "--repo", repo, "--pr", fmt.Sprint(prNumber), "--decision", w.path("decision.json"),
		"--tiers", w.path("tiers.yml"), "--out", w.path("ai.json"), "--publish")
}

func (w *world) succeedsSaying(want string) error {
	if w.exit != 0 || !strings.Contains(w.stdout, want) {
		return fmt.Errorf("exit %d, stdout %q, want success saying %q", w.exit, w.stdout, want)
	}
	return nil
}

func (w *world) succeedsWithTier(tier int) error {
	return w.succeedsSaying(fmt.Sprintf("tier %d (", tier))
}

func (w *world) failsSaying(want string) error {
	if w.exit != 1 || !strings.Contains(w.stderr, want) {
		return fmt.Errorf("exit %d, stderr %q, want failure saying %q", w.exit, w.stderr, want)
	}
	return nil
}

func (w *world) logs(want string) error {
	if !strings.Contains(w.stderr, want) {
		return fmt.Errorf("stderr %q does not say %q", w.stderr, want)
	}
	return nil
}

func (w *world) checkRunPublished(name string, tier int) error {
	c := w.github.checks
	if len(c) != 1 || c[0].Name != name || c[0].HeadSHA != headSHA || c[0].Conclusion != "success" ||
		c[0].Output.Title != fmt.Sprintf("%s: tier %d", name, tier) {
		return fmt.Errorf("check runs = %+v", c)
	}
	_, fenced, ok := strings.Cut(c[0].Output.Text, "```json\n")
	embedded, _, closed := strings.Cut(fenced, "\n```")
	if !ok || !closed {
		return fmt.Errorf("no decision in the check text: %q", c[0].Output.Text)
	}
	var rec decision.Record
	if err := json.Unmarshal([]byte(embedded), &rec); err != nil {
		return fmt.Errorf("decision in the check text: %w", err)
	}
	if rec.DetTier != tier || rec.HeadSHA != headSHA {
		return fmt.Errorf("embedded decision is tier %d for %s", rec.DetTier, rec.HeadSHA)
	}
	return nil
}

func (w *world) onlyTierLabel(want string) error {
	var got []string
	for _, l := range w.github.labels {
		if strings.HasPrefix(l, "risk:tier-") {
			got = append(got, l)
		}
	}
	if !slices.Equal(got, []string{want}) {
		return fmt.Errorf("tier labels = %q, want only %q", got, want)
	}
	return nil
}

func (w *world) stillLabelled(want string) error {
	if !slices.Contains(w.github.labels, want) {
		return fmt.Errorf("labels = %q, want %q among them", w.github.labels, want)
	}
	return nil
}

func (w *world) nothingWritten() error {
	if len(w.github.writes) != 0 {
		return fmt.Errorf("writes = %q", w.github.writes)
	}
	return nil
}

func (w *world) askedTimes(n int) error {
	if w.github.requests != n {
		return fmt.Errorf("%d requests, want %d", w.github.requests, n)
	}
	return nil
}

func (w *world) noTier() error {
	if strings.Contains(w.stdout, "tier ") {
		return fmt.Errorf("stdout reports a tier: %q", w.stdout)
	}
	switch _, err := os.Stat(w.path("decision.json")); {
	case err == nil:
		return errors.New("a decision was written")
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("looking for a decision: %w", err)
	}
	return w.nothingWritten()
}

func (w *world) decisionMatchesSchema() error {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	schema, err := c.Compile("../schema/decision.v1.json")
	if err != nil {
		return err
	}
	f, err := os.Open(w.path("decision.json"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	doc, err := jsonschema.UnmarshalJSON(f)
	if err != nil {
		return err
	}
	return schema.Validate(doc)
}

func (w *world) aiSkipped(reason string) error {
	b, err := os.ReadFile(w.path("ai.json"))
	if err != nil {
		return err
	}
	var rec decision.AIRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return err
	}
	if rec.Status != decision.AISkipped || rec.SkipReason == nil || *rec.SkipReason != reason {
		return fmt.Errorf("AI record = %s", b)
	}
	return nil
}

func (w *world) onlyNeutralCheck(name string) error {
	if !slices.Equal(w.github.writes, []string{"check run " + name}) || w.github.checks[0].Conclusion != "neutral" {
		return fmt.Errorf("writes = %q, checks = %+v", w.github.writes, w.github.checks)
	}
	return nil
}
