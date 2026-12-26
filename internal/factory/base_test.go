package factory

// Per-repo base branch (change 2026-12-17-add-an-optional-per-repo-base-setting-to):
// prompt-level tests that need no git and no Claude run.

import (
	"os"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/config"
)

func baseRequest(repos ...config.Repo) *Request {
	return &Request{App: &config.App{Key: "t", Name: "Test", IssueRepo: "o/app1", Repos: repos},
		Issue: 7, IssueURL: "https://github.com/o/app1/issues/7", Slug: "x", Date: "2026-12-17"}
}

// R7: with mixed bases, the final-check prompt pairs each repo with its own base.
func TestFinalCheckPromptPerRepoBase(t *testing.T) {
	r := baseRequest(
		config.Repo{Name: "app1", Upstream: "o/app1", Fork: "bot/app1"},
		config.Repo{Name: "app2", Upstream: "o/app2", Fork: "bot/app2", Base: "develop"},
	)
	p := (&Coordinator{}).finalCheckPrompt(r)
	for _, want := range []string{"app1 (against upstream/main): `review/app1.stat`, `review/app1.diff`", "app2 (against upstream/develop): `review/app2.stat`",
		"app1/docs/changes/2026-12-17-x/spec.md", "tests.md", "estimate"} {
		if !strings.Contains(p, want) {
			t.Errorf("final-check prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "app1 (against upstream/develop)") || strings.Contains(p, "app2 (against upstream/main)") {
		t.Errorf("a repo is paired with the wrong base:\n%s", p)
	}
	if strings.Index(p, "app1:") > strings.Index(p, "app2:") {
		t.Errorf("repos should be listed in config order:\n%s", p)
	}
}

// R9: with no base anywhere, the final check still diffs against upstream/main.
func TestFinalCheckPromptDefaultBase(t *testing.T) {
	p := (&Coordinator{}).finalCheckPrompt(baseRequest(config.Repo{Name: "app1", Upstream: "o/app1", Fork: "bot/app1"}))
	if !strings.Contains(p, "(against upstream/main)") || strings.Contains(p, "upstream/develop") || strings.Contains(p, "upstream/)") {
		t.Fatalf("final-check prompt:\n%s", p)
	}
}

// R8: every role's "This request" section shows each repo's base next to its name and upstream.
func TestSystemPromptShowsBase(t *testing.T) {
	c := &Coordinator{roles: map[string]string{RoleBA: "ba", RoleEngineer: "eng", RoleTester: "test"}}
	r := baseRequest(
		config.Repo{Name: "app1", Upstream: "o/app1", Fork: "bot/app1", Checks: []string{"true"}},
		config.Repo{Name: "app2", Upstream: "o/app2", Fork: "bot/app2", Base: "develop"},
	)
	for _, role := range []string{RoleBA, RoleEngineer, RoleTester} {
		s := c.system(role, r)
		lines := map[string]string{}
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(l, "- app1 ") {
				lines["app1"] = l
			}
			if strings.HasPrefix(l, "- app2 ") {
				lines["app2"] = l
			}
		}
		if l := lines["app1"]; !strings.Contains(l, "o/app1") || !strings.Contains(l, "main") {
			t.Errorf("%s: app1 line %q should show upstream and base main", role, l)
		}
		if l := lines["app2"]; !strings.Contains(l, "o/app2") || !strings.Contains(l, "develop") {
			t.Errorf("%s: app2 line %q should show upstream and base develop", role, l)
		}
		if !strings.Contains(s, "Checks that must pass, run from the repo root: `true`") {
			t.Errorf("%s: checks line lost:\n%s", role, s)
		}
	}
}

// R8: the BA role file doesn't hard-code main; it reads the review files the coordinator writes
// against each repo's base.
func TestBARoleHasNoHardCodedMain(t *testing.T) {
	b, err := os.ReadFile("../../roles/business-analyst.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "upstream/main") || strings.Contains(s, "latest main") {
		t.Fatal("roles/business-analyst.md still hard-codes upstream/main or \"latest main\"")
	}
	if !strings.Contains(s, "review/<repo>.diff") {
		t.Error("roles/business-analyst.md should point the BA to review/<repo>.diff")
	}
}
