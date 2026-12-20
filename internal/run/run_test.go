package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bearingsoftware/risk-gate/internal/decision"
	"github.com/bearingsoftware/risk-gate/internal/gh"
	"github.com/bearingsoftware/risk-gate/internal/ghfake"
	"github.com/bearingsoftware/risk-gate/internal/run"
)

const tiersDoc = `version: 1
default_tier: 1
tiers:
  2:
    paths: ["auth/**"]
attestation:
  label: attested
  permitted: ["boss"]
`

func opts(t *testing.T, mode, action string) run.Options {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tiers.yml")
	if err := os.WriteFile(p, []byte(tiersDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	return run.Options{
		Repo: "o/r", PR: 3, TiersPath: p, WeightsPath: "../../weights/v1.yml", Mode: mode,
		RunID: 9, RunAttempt: 2, Event: "pull_request_target", EventAction: action,
		Now: func() time.Time { return time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC) },
		Log: log.New(io.Discard, "", 0),
	}
}

func fake(labels []string, paths ...string) *ghfake.Fake {
	f := &ghfake.Fake{
		PR:           gh.PullRequest{Number: 3, Title: "feat: x", Author: "alice", BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadRef: "feat/x", HeadSHA: strings.Repeat("b", 40), Labels: labels},
		CommitsSince: map[bool]int{true: 40, false: 40},
	}
	for _, p := range paths {
		f.FileList = append(f.FileList, gh.File{Path: p, Status: "modified", Additions: 1})
	}
	return f
}

func TestAttestation(t *testing.T) {
	t.Parallel()
	label := gh.LabelEvent{Actor: "boss", At: time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)}
	stranger := gh.LabelEvent{Actor: "alice", At: label.At}
	tests := []struct {
		name        string
		mode        string
		action      string
		labels      []string
		ev          *gh.LabelEvent
		files       []string
		wantRemoved bool
		required    bool
		attested    bool
		conclusion  string
		wouldBlock  bool
	}{
		{"tier2 unattested", "enforce", "opened", nil, nil, []string{"auth/a.go"}, false, true, false, "failure", true},
		{"tier2 attested by permitted", "enforce", "labeled", []string{"attested"}, &label, []string{"auth/a.go"}, false, true, true, "success", false},
		{"tier2 labelled by non-permitted", "enforce", "labeled", []string{"attested"}, &stranger, []string{"auth/a.go"}, false, true, false, "failure", true},
		{"push removes label", "enforce", "synchronize", []string{"attested"}, &label, []string{"auth/a.go"}, true, true, false, "failure", true},
		{"push without label", "enforce", "synchronize", nil, nil, []string{"auth/a.go"}, false, true, false, "failure", true},
		{"push removes label on tier 1 too", "enforce", "synchronize", []string{"attested"}, &label, []string{"src/a.go"}, true, false, false, "success", false},
		{"tier1 needs nothing", "enforce", "opened", nil, nil, []string{"src/a.go"}, false, false, false, "success", false},
		{"shadow tier2 never fails", "shadow", "opened", nil, nil, []string{"auth/a.go"}, false, true, false, "success", true},
		{"shadow tier1", "shadow", "opened", nil, nil, []string{"src/a.go"}, false, false, false, "success", false},
		{"shadow leaves labels alone", "shadow", "synchronize", []string{"attested"}, &label, []string{"auth/a.go"}, false, true, false, "success", true},
		{"shadow attested", "shadow", "labeled", []string{"attested"}, &label, []string{"auth/a.go"}, false, true, true, "success", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := fake(tc.labels, tc.files...)
			f.LabelEv = tc.ev
			rec, err := run.Run(context.Background(), opts(t, tc.mode, tc.action), f)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(f.Removed) == 1; got != tc.wantRemoved {
				t.Errorf("removed = %v", f.Removed)
			}
			if tc.wantRemoved && f.Removed[0] != "attested" {
				t.Errorf("removed %v", f.Removed)
			}
			a := rec.Attestation
			if a.Required != tc.required || a.Attested != tc.attested || a.Label != "attested" {
				t.Errorf("attestation = %+v", a)
			}
			if rec.Check.Conclusion != tc.conclusion || rec.Check.WouldBlock != tc.wouldBlock {
				t.Errorf("check = %+v", rec.Check)
			}
		})
	}
}

func TestAttestedRecordsActor(t *testing.T) {
	t.Parallel()
	f := fake([]string{"attested"}, "auth/a.go")
	f.LabelEv = &gh.LabelEvent{Actor: "boss", At: time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)}
	rec, err := run.Run(context.Background(), opts(t, "enforce", "labeled"), f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Attestation.By == nil || *rec.Attestation.By != "boss" || rec.Attestation.At == nil || rec.Attestation.At.Hour() != 9 {
		t.Fatalf("attestation = %+v", rec.Attestation)
	}
	if rec.Run.Event != "pull_request" || rec.Run.ID != 9 || rec.Run.Attempt != 2 || rec.Run.Action != "labeled" {
		t.Fatalf("run = %+v", rec.Run)
	}
}

func TestEnforceNeedsAttestationBlock(t *testing.T) {
	t.Parallel()
	o := opts(t, "enforce", "opened")
	if err := os.WriteFile(o.TiersPath, []byte("version: 1\ndefault_tier: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Run(context.Background(), o, fake(nil, "a.go")); err == nil {
		t.Fatal("expected an error")
	}
}

func TestBadInputs(t *testing.T) {
	t.Parallel()
	o := opts(t, "bogus", "")
	if _, err := run.Run(context.Background(), o, fake(nil, "a.go")); err == nil {
		t.Error("bad mode accepted")
	}
	o = opts(t, "shadow", "")
	o.Event = "push"
	if _, err := run.Run(context.Background(), o, fake(nil, "a.go")); err == nil {
		t.Error("unsupported event accepted")
	}
}

func TestPublishCheckRun(t *testing.T) {
	t.Parallel()
	f := fake(nil, "auth/a.go")
	o := opts(t, "enforce", "opened")
	o.Publish = true
	rec, err := run.Run(context.Background(), o, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Checks) != 1 {
		t.Fatalf("checks = %d", len(f.Checks))
	}
	c := f.Checks[0]
	if c.Name != "risk-gate" || c.HeadSHA != rec.HeadSHA || c.Conclusion != "failure" {
		t.Fatalf("check = %+v", c)
	}
	if !strings.HasPrefix(c.Text, "<!-- risk-gate:decision v1 -->\n```json\n") || !strings.HasSuffix(c.Text, "\n```\n") {
		t.Fatalf("text = %q", c.Text)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(c.Text, "<!-- risk-gate:decision v1 -->\n```json\n"), "\n```\n")
	var back decision.Record
	if err := json.Unmarshal([]byte(body), &back); err != nil || back.PR != 3 || back.DetTier != 2 {
		t.Fatalf("embedded json: %v %+v", err, back)
	}
	if !strings.Contains(c.Summary, "| Tier | 2 |") {
		t.Fatalf("summary = %q", c.Summary)
	}

	f2 := fake(nil, "a.go")
	if _, err := run.Run(context.Background(), opts(t, "shadow", "opened"), f2); err != nil || len(f2.Checks) != 0 {
		t.Fatalf("published without --publish: %v %d", err, len(f2.Checks))
	}
}

func TestFirstTimeContributor(t *testing.T) {
	t.Parallel()
	f := fake(nil, "src/a.go")
	f.CommitsSince = map[bool]int{true: 0, false: 0}
	rec, err := run.Run(context.Background(), opts(t, "shadow", "opened"), f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Inputs.FirstTimeContributor == nil || !*rec.Inputs.FirstTimeContributor || rec.DetTier != 2 {
		t.Fatalf("first-time = %v det = %d", rec.Inputs.FirstTimeContributor, rec.DetTier)
	}
	f.CommitsSince = map[bool]int{true: 0, false: 8}
	rec, _ = run.Run(context.Background(), opts(t, "shadow", "opened"), f)
	if *rec.Inputs.FirstTimeContributor || *rec.Inputs.AuthorCommits180d != 0 || rec.DetTier != 1 {
		t.Fatalf("lapsed contributor: %v %v det %d", *rec.Inputs.FirstTimeContributor, *rec.Inputs.AuthorCommits180d, rec.DetTier)
	}
}

func TestHotFilesNeedMoreThanThreePRs(t *testing.T) {
	t.Parallel()
	f := fake(nil, "src/a.go", "src/b.go", "src/c.go")
	f.Merged = gh.MergedPRs{Examined: 4, Files: [][]string{
		{"src/a.go", "src/b.go", "src/b.go"},
		{"src/a.go", "src/b.go"},
		{"src/a.go", "src/b.go", "src/c.go"},
		{"src/a.go", "src/c.go"},
	}}
	rec, err := run.Run(context.Background(), opts(t, "shadow", "opened"), f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Inputs.HotFiles == nil || *rec.Inputs.HotFiles != 1 {
		t.Fatalf("hot files = %v", rec.Inputs.HotFiles)
	}
}

func TestHotFilesHonourWeights(t *testing.T) {
	t.Parallel()
	merged := gh.MergedPRs{Examined: 5, Files: [][]string{
		{"src/a.go"}, {"src/a.go"}, {"src/a.go"}, {"src/a.go"}, {"src/a.go"},
	}}
	tests := []struct {
		name    string
		weights string
		want    int
	}{
		{"v1 threshold 3, five PRs touch it", "../../weights/v1.yml", 1},
		{"v2 threshold 8, five PRs do not", "../../weights/v2.yml", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := fake(nil, "src/a.go")
			f.Merged = merged
			o := opts(t, "shadow", "opened")
			o.WeightsPath = tc.weights
			rec, err := run.Run(context.Background(), o, f)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Inputs.HotFiles == nil || *rec.Inputs.HotFiles != tc.want {
				t.Fatalf("hot files = %v, want %d", rec.Inputs.HotFiles, tc.want)
			}
		})
	}
}

func TestOptionalSignals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	base := write("base.sarif", `{"runs":[{"tool":{"driver":{"rules":[]}},"results":[
	  {"ruleId":"r1","level":"error","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.go"}}}]}]}]}`)
	head := write("head.sarif", `{"runs":[{"tool":{"driver":{"rules":[{"id":"r3","properties":{"security-severity":"7.5"}}]}},"results":[
	  {"ruleId":"r1","level":"error","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.go"}}}]},
	  {"ruleId":"r2","level":"error","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.go"}}}]},
	  {"ruleId":"r3","level":"warning","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"b.go"}}}]},
	  {"ruleId":"r4","level":"warning","message":{"text":"m"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"b.go"}}}]}]}]}`)
	covBase, covHead := write("cb", "81.5\n"), write("ch", "80.0%\n")

	o := opts(t, "shadow", "opened")
	o.SarifBase, o.SarifHead, o.CoverageBase, o.CoverageHead = base, head, covBase, covHead
	yes := true
	o.APIBreak = &yes
	rec, err := run.Run(context.Background(), o, fake(nil, "src/a.go"))
	if err != nil {
		t.Fatal(err)
	}
	i := rec.Inputs
	if i.SastNewHigh == nil || *i.SastNewHigh != 2 {
		t.Fatalf("sast = %v", i.SastNewHigh)
	}
	if i.CoverageDelta == nil || *i.CoverageDelta > -1.49 || *i.CoverageDelta < -1.51 {
		t.Fatalf("coverage = %v", i.CoverageDelta)
	}
	if i.APIBreak == nil || !*i.APIBreak || rec.DetTier != 2 {
		t.Fatalf("api = %v det %d", i.APIBreak, rec.DetTier)
	}
	for _, u := range rec.Unavailable {
		if u == "sast_new_high" || u == "coverage_delta" || u == "api_break" {
			t.Fatalf("unavailable = %v", rec.Unavailable)
		}
	}

	o.SarifHead = ""
	rec, _ = run.Run(context.Background(), o, fake(nil, "src/a.go"))
	if rec.Inputs.SastNewHigh != nil {
		t.Fatal("sast computed from a single file")
	}
}

func TestRecordedOnlyRepoNeverRequiresAttestation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"shadow"} {
		o := opts(t, mode, "opened")
		if err := os.WriteFile(o.TiersPath, []byte("version: 1\ndefault_tier: 1\ntiers:\n  2:\n    paths: [\"auth/**\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec, err := run.Run(context.Background(), o, fake(nil, "auth/a.go"))
		if err != nil {
			t.Fatal(err)
		}
		if rec.DetTier != 2 || rec.Attestation.Required || rec.Check.WouldBlock || rec.Attestation.Label != "tier2-self-reviewed" {
			t.Fatalf("rec = %+v %+v", rec.Attestation, rec.Check)
		}
	}
}

func TestFileListIncompleteFloor(t *testing.T) {
	t.Parallel()
	f := fake(nil, "src/a.go")
	f.PR.ChangedFiles = 3001
	rec, err := run.Run(context.Background(), opts(t, "shadow", "opened"), f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.DetTier != 2 || len(rec.Floors) == 0 || rec.Floors[len(rec.Floors)-1].Rule != "file_list_incomplete" {
		t.Fatalf("floors = %+v det %d", rec.Floors, rec.DetTier)
	}
	f.PR.ChangedFiles = 1
	rec, _ = run.Run(context.Background(), opts(t, "shadow", "opened"), f)
	if rec.DetTier != 1 {
		t.Fatalf("complete list raised tier: %d", rec.DetTier)
	}
}

func TestStaleAttestationLabel(t *testing.T) {
	t.Parallel()
	labelAt := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	before := func(h int) time.Time { return time.Date(2026, 11, 24, h, 0, 0, 0, time.UTC) }
	ptrT := func(t time.Time) *time.Time { return &t }
	tests := []struct {
		name   string
		commit time.Time
		force  *time.Time
		fresh  bool
	}{
		{"label after commit", before(8), nil, true},
		{"commit after label", before(10), nil, false},
		{"commit at same instant", labelAt, nil, false},
		{"force push after label", before(8), ptrT(before(10)), false},
		{"force push before label", before(7), ptrT(before(8)), true},
	}
	for _, tc := range tests {
		for _, mode := range []string{"shadow", "enforce"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				f := fake([]string{"attested"}, "auth/a.go")
				f.LabelEv = &gh.LabelEvent{Actor: "boss", At: labelAt}
				f.CommitDate, f.ForcePush = tc.commit, tc.force
				rec, err := run.Run(context.Background(), opts(t, mode, "labeled"), f)
				if err != nil {
					t.Fatal(err)
				}
				if rec.Attestation.Attested != tc.fresh || rec.Check.WouldBlock == tc.fresh {
					t.Fatalf("attested %v would_block %v", rec.Attestation.Attested, rec.Check.WouldBlock)
				}
				wantConclusion := "success"
				if mode == "enforce" && !tc.fresh {
					wantConclusion = "failure"
				}
				if rec.Check.Conclusion != wantConclusion {
					t.Fatalf("conclusion %s", rec.Check.Conclusion)
				}
			})
		}
	}
}

func TestLabelRemovalFailureFailsEnforce(t *testing.T) {
	t.Parallel()
	label := gh.LabelEvent{Actor: "boss", At: time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		files      []string
		conclusion string
		block      bool
	}{{[]string{"auth/a.go"}, "failure", true}, {[]string{"src/a.go"}, "success", false}} {
		f := fake([]string{"attested"}, tc.files...)
		f.LabelEv = &label
		f.RemoveErr = io.ErrUnexpectedEOF
		rec, err := run.Run(context.Background(), opts(t, "enforce", "synchronize"), f)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Check.Conclusion != tc.conclusion || rec.Check.WouldBlock != tc.block || rec.Attestation.Attested {
			t.Fatalf("%v: check %+v attested %v", tc.files, rec.Check, rec.Attestation.Attested)
		}
	}
	f := fake([]string{"attested"}, "auth/a.go")
	f.LabelEv = &label
	f.RemoveErr = io.ErrUnexpectedEOF
	rec, _ := run.Run(context.Background(), opts(t, "shadow", "synchronize"), f)
	if rec.Check.Conclusion != "success" {
		t.Fatalf("shadow conclusion %s", rec.Check.Conclusion)
	}
}

func TestTenureLookupFailureBlocksTier0(t *testing.T) {
	t.Parallel()
	doc := "version: 1\ndefault_tier: 1\ntiers:\n  0:\n    paths: [\"docs/**\"]\n"
	f := fake(nil, "docs/a.md")
	o := opts(t, "shadow", "opened")
	if err := os.WriteFile(o.TiersPath, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := run.Run(context.Background(), o, f)
	if err != nil || rec.DetTier != 0 {
		t.Fatalf("baseline: det %d err %v", rec.DetTier, err)
	}
	f.CommitsErr = io.ErrUnexpectedEOF
	rec, err = run.Run(context.Background(), o, f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.DetTier != 1 || rec.Inputs.AuthorCommits180d != nil || rec.Inputs.FirstTimeContributor != nil {
		t.Fatalf("det %d inputs %+v", rec.DetTier, rec.Inputs)
	}
	var found bool
	for _, u := range rec.Unavailable {
		found = found || u == "author_commits_180d"
	}
	if !found {
		t.Fatalf("unavailable = %v", rec.Unavailable)
	}
}

func TestTierLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		labels      []string
		files       []string
		wantAdded   []string
		wantRemoved []string
	}{
		{"none present", nil, []string{"src/a.go"}, []string{"risk:tier-1"}, nil},
		{"replaces other tiers", []string{"risk:tier-0", "risk:tier-1", "keep"}, []string{"auth/a.go"}, []string{"risk:tier-2"}, []string{"risk:tier-0", "risk:tier-1"}},
		{"already right", []string{"risk:tier-2"}, []string{"auth/a.go"}, []string{"risk:tier-2"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := fake(tc.labels, tc.files...)
			o := opts(t, "shadow", "opened")
			o.Label = true
			if _, err := run.Run(context.Background(), o, f); err != nil {
				t.Fatal(err)
			}
			if strings.Join(f.Added, ",") != strings.Join(tc.wantAdded, ",") || strings.Join(f.Removed, ",") != strings.Join(tc.wantRemoved, ",") {
				t.Fatalf("added %v removed %v", f.Added, f.Removed)
			}
		})
	}
}

func TestLabelFailureDoesNotFailRun(t *testing.T) {
	t.Parallel()
	f := fake([]string{"risk:tier-1"}, "auth/a.go")
	f.RemoveErr = io.ErrUnexpectedEOF
	o := opts(t, "shadow", "opened")
	o.Label = true
	if _, err := run.Run(context.Background(), o, f); err != nil {
		t.Fatalf("run failed: %v", err)
	}
}

func TestForkPRSkipsWrites(t *testing.T) {
	t.Parallel()
	f := fake([]string{"risk:tier-0"}, "auth/a.go")
	f.PR.Fork = true
	o := opts(t, "shadow", "opened")
	o.Publish, o.Label = true, true
	var logs strings.Builder
	o.Log = log.New(&logs, "", 0)
	rec, err := run.Run(context.Background(), o, f)
	if err != nil {
		t.Fatal(err)
	}
	if rec.DetTier != 2 || len(f.Checks) != 0 || len(f.Added) != 0 || len(f.Removed) != 0 {
		t.Fatalf("writes on fork: checks %d added %v removed %v", len(f.Checks), f.Added, f.Removed)
	}
	if !strings.Contains(logs.String(), "::notice::") {
		t.Fatalf("logs = %q", logs.String())
	}
}

func TestPublishForbidden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode    string
		wantErr bool
	}{{"shadow", false}, {"enforce", true}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			f := fake(nil, "auth/a.go")
			f.CheckErr = &gh.StatusError{Method: "POST", Path: "/check-runs", Status: 403}
			o := opts(t, tc.mode, "opened")
			o.Publish, o.Label = true, true
			var logs strings.Builder
			o.Log = log.New(&logs, "", 0)
			rec, err := run.Run(context.Background(), o, f)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if len(f.Added) != 0 || len(f.Removed) != 0 {
				t.Fatalf("label written: %v %v", f.Added, f.Removed)
			}
			if !tc.wantErr && (rec.DetTier != 2 || !strings.Contains(logs.String(), "::warning::")) {
				t.Fatalf("tier %d logs %q", rec.DetTier, logs.String())
			}
		})
	}
}

func TestReleaseWaiverChecksEveryCommit(t *testing.T) {
	t.Parallel()
	const bot = "release-please[bot]"
	head := strings.Repeat("b", 40)
	doc := strings.Replace(tiersDoc, `paths: ["auth/**"]`, `paths: ["auth/**", "package.json", "weights/**"]`, 1) + `release:
  heads: ["release-please--*"]
  author: "` + bot + `"
  paths: ["package.json", "CHANGELOG.md"]
  version_files: ["package.json"]
`
	good := func() []gh.PRCommit {
		return []gh.PRCommit{{SHA: strings.Repeat("a", 40), Author: bot, Committer: "web-flow", Verified: true}, {SHA: head, Author: "Release-Please[bot]", Committer: bot, Verified: true}}
	}
	with := func(f func(c []gh.PRCommit) []gh.PRCommit) []gh.PRCommit { return f(good()) }
	verOnly := gh.File{Path: "package.json", Status: "modified", Additions: 1, Deletions: 1, Patch: "@@ -1,3 +1,3 @@\n {\n-  \"version\": \"1.0.0\",\n+  \"version\": \"1.1.0\",\n }"}
	verFile := func(v string) gh.File {
		return gh.File{Path: "package.json", Status: "modified", Additions: 1, Deletions: 1, Patch: "@@ -1 +1 @@\n-  \"version\": \"1.0.0\",\n+  \"version\": " + v + ","}
	}
	tests := []struct {
		name    string
		commits []gh.PRCommit
		err     error
		n       int
		file    gh.File
		want    int
	}{
		{"all bot verified", good(), nil, 2, verOnly, 1},
		{"one human commit", with(func(c []gh.PRCommit) []gh.PRCommit { c[0].Author = "mallory"; return c }), nil, 2, verOnly, 2},
		{"null author", with(func(c []gh.PRCommit) []gh.PRCommit { c[0].Author = ""; return c }), nil, 2, verOnly, 2},
		{"bot author unverified", with(func(c []gh.PRCommit) []gh.PRCommit { c[0].Verified = false; return c }), nil, 2, verOnly, 2},
		{"human author verified", with(func(c []gh.PRCommit) []gh.PRCommit {
			c[0].Author = "mallory"
			return c
		}), nil, 2, verOnly, 2},
		{"bot author human committer verified", with(func(c []gh.PRCommit) []gh.PRCommit { c[0].Committer = "mallory"; return c }), nil, 2, verOnly, 2},
		{"missing committer", with(func(c []gh.PRCommit) []gh.PRCommit { c[0].Committer = ""; return c }), nil, 2, verOnly, 2},
		{"shell version", good(), nil, 2, verFile(`"curl x|sh"`), 2},
		{"git url version", good(), nil, 2, verFile(`"git+https://evil.example/x.git"`), 2},
		{"semver version", good(), nil, 2, verFile(`"0.3.20"`), 1},
		{"semver prerelease build", good(), nil, 2, verFile(`"1.0.0-rc.1+build.5"`), 1},
		{"last commit is not the head", with(func(c []gh.PRCommit) []gh.PRCommit { c[1].SHA = strings.Repeat("c", 40); return c }), nil, 2, verOnly, 2},
		{"fetch error", nil, errors.New("boom"), 2, verOnly, 2},
		{"count mismatch", good()[:1], nil, 2, verOnly, 2},
		{"over the endpoint cap", good(), nil, 251, verOnly, 2},
		{"postinstall added", good(), nil, 2, gh.File{Path: "package.json", Status: "modified", Additions: 2, Deletions: 1, Patch: "@@ -1 +1,2 @@\n-  \"version\": \"1.0.0\",\n+  \"version\": \"1.1.0\",\n+  \"postinstall\": \"curl x | sh\","}, 2},
		{"dependency bump", good(), nil, 2, gh.File{Path: "package.json", Status: "modified", Additions: 1, Deletions: 1, Patch: "@@ -1 +1 @@\n-  \"left-pad\": \"1.0.0\"\n+  \"left-pad\": \"1.0.1\""}, 2},
		{"missing patch", good(), nil, 2, gh.File{Path: "package.json", Status: "modified", Additions: 1, Deletions: 1}, 2},
		{"truncated patch", good(), nil, 2, gh.File{Path: "package.json", Status: "modified", Additions: 5, Deletions: 1, Patch: verOnly.Patch}, 2},
		{"directory named like a release file", good(), nil, 2, gh.File{Path: "weights/package.json/x.yaml", Status: "modified", Additions: 1}, 2},
		{"nested package.json", good(), nil, 2, gh.File{Path: "weights/package.json", Status: "modified", Additions: 1, Deletions: 1, Patch: verOnly.Patch}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := opts(t, "shadow", "opened")
			if err := os.WriteFile(o.TiersPath, []byte(doc), 0o644); err != nil {
				t.Fatal(err)
			}
			f := fake(nil)
			f.FileList = []gh.File{tc.file}
			f.PR.Author, f.PR.AuthorBot, f.PR.HeadRef, f.PR.Commits, f.PR.HeadSHA = bot, true, "release-please--branches--main", tc.n, head
			f.PR.ChangedFiles = 1
			f.PRCommitList, f.PRCommitsErr = tc.commits, tc.err
			rec, err := run.Run(context.Background(), o, f)
			if err != nil {
				t.Fatal(err)
			}
			var rules []string
			for _, fl := range rec.Floors {
				rules = append(rules, fl.Rule)
			}
			if rec.DetTier != tc.want || slices.Contains(rules, "tier2_path_waived") != (tc.want == 1) {
				t.Fatalf("det %d floors %+v, want tier %d", rec.DetTier, rec.Floors, tc.want)
			}
		})
	}
}

func TestWorkflowMinorFailsClosed(t *testing.T) {
	t.Parallel()
	const wf = ".github/workflows/ci.yml"
	baseSHA, headSHA := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tests := []struct {
		name        string
		contents    map[string][]byte
		err         error
		wantControl bool
	}{
		{"plain run edit", map[string][]byte{
			baseSHA + ":" + wf: []byte("jobs:\n  t:\n    steps:\n      - run: go test ./...\n"),
			headSHA + ":" + wf: []byte("jobs:\n  t:\n    steps:\n      - run: go test -race ./...\n"),
		}, nil, false},
		{"fetch error", nil, errors.New("boom"), true},
		{"missing at head", map[string][]byte{baseSHA + ":" + wf: []byte("jobs: {}\n")}, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := fake(nil, wf)
			f.Contents, f.ContentsErr = tc.contents, tc.err
			rec, err := run.Run(context.Background(), opts(t, "shadow", "opened"), f)
			if err != nil {
				t.Fatal(err)
			}
			hasControl := slices.ContainsFunc(rec.Floors, func(fl decision.Floor) bool { return fl.Rule == "control_file" })
			if hasControl != tc.wantControl {
				t.Fatalf("control_file = %v, want %v (floors %+v)", hasControl, tc.wantControl, rec.Floors)
			}
		})
	}
}
