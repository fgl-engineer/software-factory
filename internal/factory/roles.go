package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	RoleBA       = "business-analyst"
	RoleEngineer = "engineer"
	RoleTester   = "e2e-tester"
)

var roleDisplay = map[string]string{
	RoleBA:       "Business Analyst",
	RoleEngineer: "Software Engineer",
	RoleTester:   "E2E Tester",
}

// The business analyst only reads; anything not listed is denied (permission mode dontAsk).
var baTools = []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git show:*)", "Bash(git diff:*)",
	"Bash(git status:*)", "Bash(ls:*)"}

// LoadRoles reads roles/<role>.md for each role.
func LoadRoles(dir string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range []string{RoleBA, RoleEngineer, RoleTester} {
		b, err := os.ReadFile(filepath.Join(dir, r+".md"))
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", r, err)
		}
		out[r] = strings.TrimSpace(string(b))
	}
	return out, nil
}

// Structured outputs each step must return (claude --json-schema).
const (
	schemaBA = `{"type":"object","properties":{
"status":{"type":"string","enum":["questions","ready","split"]},
"message":{"type":"string","description":"For questions: the questions for Phil. For ready: a short summary of the requirements for Slack. For split: one or two sentences on why these are separate requests."},
"title":{"type":"string","description":"A short title for the request (under 70 characters)."},
"requirements_markdown":{"type":"string","description":"When ready: the full requirements document in Markdown. Empty for questions."},
"kind":{"type":"string","enum":["feature","fix","rework","chore"],"description":"feature: new behaviour. fix: a defect in older behaviour. rework: redoing or repairing something delivered in the last 30 days. chore: upkeep with no behaviour change."},
"rework_of":{"type":"string","description":"For rework: the issue(s) or PR(s) being redone, as owner/repo#123. Otherwise empty."},
"estimate_hours":{"type":"number","description":"When ready: hours a competent engineer who knows this codebase would need to deliver these requirements by hand. 0 for questions."},
"estimate_reasoning":{"type":"string","description":"When ready: the pieces and roughly how long each takes. Empty for questions."},
"summary":{"type":"string","description":"When ready: one or two plain sentences on what changes for the person who asked. No requirement numbers, file names or jargon. Empty otherwise."},
"features":{"type":"array","description":"For split: two or more separate requests, each opened in its own thread once Phil approves. Empty otherwise.","items":{"type":"object","properties":{
  "title":{"type":"string","description":"A short title for this feature (under 70 characters)."},
  "request":{"type":"string","description":"The request text the factory posts as a new request once Phil approves the split, written so it stands on its own: what he asked for this feature, in his terms, with any detail from the original request that applies to it."},
  "after":{"type":"array","items":{"type":"integer"},"description":"The numbers (from 1, in this list) of the earlier features that must be merged before this one is started. Empty if it can be built without them."}},
  "required":["title","request","after"]}}},
"required":["status","message","title","requirements_markdown","kind","rework_of","estimate_hours","estimate_reasoning","summary","features"]}`

	schemaBACheck = `{"type":"object","properties":{
"status":{"type":"string","enum":["pass","fail"]},
"notes":{"type":"string","description":"For fail: each unmet requirement and what's missing. For pass: one or two sentences."},
"estimate_hours":{"type":"number","description":"Engineering hours this change would have taken a competent engineer by hand, including requirements, spec, tests and review."},
"estimate_reasoning":{"type":"string"},
"check_steps":{"type":"array","description":"For pass: the steps that check it after the merge, most important first: at most 3 for the owner (the person who asked) to look at on the live app, plus host steps for the admin and what the tests already prove. Empty for fail.","items":{"type":"object","properties":{
  "owner":{"type":"string","enum":["owner","admin","tests"],"description":"Who does it. owner: the person who asked opens a page, looks and says if it's right, in a minute or less (at most 3 such steps). admin: host work (commands allowed). tests: an automated test already proves it."},
  "do":{"type":"string","description":"One sentence: where to go and what to click or type. For owner: no commands, code, API paths, file names or host names."},
  "expect":{"type":"string","description":"One sentence: what they should see if it works."},
  "link":{"type":"string","description":"Full address of the page, under one of the live addresses given in the prompt. Empty if there is none."},
  "test":{"type":"string","description":"For tests: the test that covers it (its name, and file if useful). Empty otherwise."},
  "changes":{"type":"string","description":"For owner: the real data, live listing or price the step changes, only when that change is the feature itself. Empty if the step only looks."},
  "undo":{"type":"string","description":"When changes is set: how to undo it. Empty otherwise."}},
  "required":["owner","do","expect","link","test","changes","undo"]}}},
"required":["status","notes","estimate_hours","estimate_reasoning","check_steps"]}`

	schemaEngineer = `{"type":"object","properties":{
"status":{"type":"string","enum":["ready","blocked"]},
"summary":{"type":"string","description":"What you did, briefly. For blocked: what's blocking and what you need from Phil."}},
"required":["status","summary"]}`

	schemaTester = `{"type":"object","properties":{
"status":{"type":"string","enum":["ready","blocked"]},
"summary":{"type":"string"},
"test_commands":{"type":"array","items":{"type":"object","properties":{
  "repo":{"type":"string","description":"Repo folder name."},
  "command":{"type":"string","description":"Shell command, run from the repo root, that runs the new acceptance tests."}},
  "required":["repo","command"]}}},
"required":["status","summary","test_commands"]}`
)

type baOut struct {
	Status            string         `json:"status"`
	Message           string         `json:"message"`
	Title             string         `json:"title"`
	Requirements      string         `json:"requirements_markdown"`
	Kind              string         `json:"kind"`
	ReworkOf          string         `json:"rework_of"`
	EstimateHours     float64        `json:"estimate_hours"`
	EstimateReasoning string         `json:"estimate_reasoning"`
	Summary           string         `json:"summary"`
	Features          []splitFeature `json:"features"`
	Routing           []routeEntry   `json:"routing,omitempty"` // only with base_domain set (routing.go)
}

// splitFeature is one of the separate requests the business analyst split a request into.
type splitFeature struct {
	Title   string   `json:"title"`
	Request string   `json:"request"`
	After   []int    `json:"after,omitempty"` // the features (from 1) that must merge before this one starts
	Refs    []string `json:"refs,omitempty"`  // other requests that must (a plan's; the analyst doesn't set it)

	Priority string `json:"priority,omitempty"` // a plan part's own level (the analyst doesn't set it)
}

type baCheckOut struct {
	Status        string       `json:"status"`
	Notes         string       `json:"notes"`
	EstimateHours float64      `json:"estimate_hours"`
	Reasoning     string       `json:"estimate_reasoning"`
	Steps         []checkStep  `json:"check_steps"`
	Routing       []routeEntry `json:"routing,omitempty"` // only when a routing block is saved (routing.go)
}

type engOut struct {
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

type testerOut struct {
	Status   string        `json:"status"`
	Summary  string        `json:"summary"`
	Commands []TestCommand `json:"test_commands"`
}
