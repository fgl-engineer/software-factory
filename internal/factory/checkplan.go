package factory

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
)

// Who checks what. Each step the business analyst writes has an owner: the person who asked (a quick
// look at a page), the admin (host work) or the tests (what they already prove). The steps are saved
// as written; planSteps sorts them each time they're shown, so the merge post and the "what shipped"
// answers agree, and it enforces the rules the analyst is asked to follow: steps without a real owner,
// owner steps with commands or setup in them, data-changing steps without an undo and owner steps past
// the third are never shown to the owner, and the thread says how many were left out.

// stepPlan is a checklist's steps, sorted by who does them.
type stepPlan struct {
	empty               bool // no steps were saved
	legacy              bool // saved before owners existed: shown as they always were
	owner, admin, tests []checkStep
	unowned             int // no owner, an unknown one, a tests step naming no test, an owner step that isn't a look
	overCap             int // owner steps past maxOwnerSteps
	unsafeChange        int // owner steps that change real data without saying so and how to undo it
	incomplete          int // owner steps that don't say what to expect
}

// notNeeded reports whether the request has steps, none of them for the owner.
func (p stepPlan) notNeeded() bool { return !p.empty && !p.legacy && len(p.owner) == 0 }

var (
	// What the owner's steps must not contain: code, commands, API paths, file names, hosts (R6) and
	// setup that belongs under After merging (R8).
	commandRE = regexp.MustCompile("`|(?:^|\\s)\\$\\s|&&|\\s\\|\\s|\\s--[a-z]|(?i:\\b(?:sudo|ssh|scp|curl|wget|systemctl|journalctl|docker|kubectl|psql|sqlite3|goose|crontab|npm|npx|pip)\\b|\\bgo (?:run|test|build)\\b|\\bgit (?:pull|push|checkout|log|status)\\b|\\bpython3? +\\S+\\.py\\b)")
	apiPathRE = regexp.MustCompile(`\b(?:GET|POST|PUT|PATCH|DELETE)\s+/|(?:^|[\s(])/(?:api|v\d+)(?:/|\b)`)
	fileRE    = regexp.MustCompile(`(?i)\b[\w.-]+\.(?:go|py|ts|tsx|js|jsx|json|ya?ml|sql|md|sh|env|toml|ini|conf|cfg|service|timer|log|txt|csv|html|css)\b|(?:^|\s)\.env\b`)
	sysPathRE = regexp.MustCompile(`(?:^|[\s(])(?:~|\.{1,2})?/(?:etc|var|home|opt|usr|srv|tmp)/|(?:^|[\s(])~/`)
	hostRE    = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b|(?i:\blocalhost\b|\b[a-z][\w-]*:\d{2,5}\b|https?://|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:com|net|org|io|dev|app|local|lan|internal|home|arpa|test|example)\b)`)
	setupRE   = regexp.MustCompile(`(?i)\bmigrations?\b|\b(?:re)?deploy\b|\binstall\b|\brestart\b`)
	hostWord  = regexp.MustCompile(`(?i)\b(?:server|host|cron|timer|systemd|log file|logs)\b`)
	// What changes real data (R7): a strong verb, or a verb on something real.
	changesRE = regexp.MustCompile(`(?i)\b(?:buy|purchase|sell|delete|delist|relist|publish|refund|withdraw|transfer)\b|\b(?:change|set|edit|update|raise|lower|save|remove|cancel|add|create|submit|send)\b[^.]{0,40}?\b(?:price|listing|offer|quantity|stock|inventory|order|card|item|record|sale|message|email)s?\b`)
)

// forbiddenForOwner reports whether text has something the owner's steps mustn't: code, a command, an
// API path, a file name, a host or address, or setup.
func forbiddenForOwner(text string) bool {
	for _, re := range []*regexp.Regexp{commandRE, apiPathRE, fileRE, sysPathRE, hostRE, setupRE} {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// looksLikeHostWork reports whether text is work on a host, for the admin.
func looksLikeHostWork(text string) bool {
	for _, re := range []*regexp.Regexp{commandRE, sysPathRE, hostRE, setupRE, hostWord} {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// changesRealData reports whether a step's text changes real data, a listing or a price.
func changesRealData(text string) bool { return changesRE.MatchString(text) }

// planSteps sorts stored steps by owner and applies the rules, keeping the order they were written in.
func planSteps(stored string) stepPlan {
	var steps []checkStep
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &steps); err != nil {
			log.Printf("steps: %v", err)
		}
	}
	p := stepPlan{empty: len(steps) == 0, legacy: true}
	for _, s := range steps {
		p.legacy = p.legacy && s.Owner == nil
	}
	if p.empty || p.legacy {
		p.legacy = !p.empty
		return p
	}
	for _, s := range steps {
		owner := ""
		if s.Owner != nil {
			owner = strings.ToLower(strings.TrimSpace(*s.Owner))
		}
		switch owner {
		case stepTests:
			if strings.TrimSpace(s.Test) == "" {
				p.unowned++
			} else {
				p.tests = append(p.tests, s)
			}
		case stepAdmin:
			p.admin = append(p.admin, s)
		case stepOwner:
			seen := strings.Join([]string{s.Do, s.Expect, s.Changes, s.Undo}, " \n ")
			switch {
			case forbiddenForOwner(seen):
				if looksLikeHostWork(seen) {
					p.admin = append(p.admin, s)
				} else {
					p.unowned++
				}
			case (s.Changes == "" && changesRealData(s.Do+" \n "+s.Expect)) || (s.Changes != "" && s.Undo == ""):
				p.unsafeChange++
			case s.Expect == "":
				p.incomplete++
			case len(p.owner) == maxOwnerSteps:
				p.overCap++
			default:
				p.owner = append(p.owner, s)
			}
		default:
			p.unowned++
		}
	}
	return p
}

// ownerNames are the names check posts give the owner and the admin: step_owners' first two.
func (c *Coordinator) ownerNames() (owner, admin string) {
	names := c.cfg.StepOwnerNames()
	owner, admin = names[0], "Admin"
	if len(names) > 1 {
		admin = names[1]
	}
	return owner, admin
}

func countf(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf(one, n)
	}
	return fmt.Sprintf(many, n)
}

// ownerParts is the owner's group: a label, then one part per step.
func ownerParts(p stepPlan, owner string) []string {
	if len(p.owner) == 0 {
		return nil
	}
	out := []string{"*For " + slackEscape.Replace(owner) + ":*"}
	for i, s := range p.owner {
		line := fmt.Sprintf("*%d.* ", i+1)
		if s.Changes != "" {
			line += "_This changes real data:_ " + slackEscape.Replace(s.Changes) + " _To undo:_ " + slackEscape.Replace(s.Undo) + "\n"
		}
		line += slackEscape.Replace(s.Do)
		if s.Link != "" {
			line += " (<" + slackEscape.Replace(s.Link) + "|open>)"
		}
		out = append(out, line+"\n_You should see:_ "+slackEscape.Replace(s.Expect))
	}
	return out
}

// omittedNotes says, in plain text, how many steps were left out and why ("" when none were).
func omittedNotes(p stepPlan, owner string) string {
	o := slackEscape.Replace(owner)
	var lines []string
	if p.unowned > 0 {
		lines = append(lines, countf(p.unowned, "%d step was left out because nobody owns it.", "%d steps were left out because nobody owns them."))
	}
	if p.overCap > 0 {
		lines = append(lines, countf(p.overCap, "%d more step for "+o+" was left out", "%d more steps for "+o+" were left out")+
			fmt.Sprintf(": the check asks for %d at most.", maxOwnerSteps))
	}
	if p.unsafeChange > 0 {
		lines = append(lines, countf(p.unsafeChange, "%d step for "+o+" was left out because it changes real data without saying so and how to undo it.",
			"%d steps for "+o+" were left out because they change real data without saying so and how to undo it."))
	}
	if p.incomplete > 0 {
		lines = append(lines, countf(p.incomplete, "%d step for "+o+" was left out because it doesn't say what to expect.",
			"%d steps for "+o+" were left out because they don't say what to expect."))
	}
	return strings.Join(lines, "\n")
}

// adminBlock is the admin's steps as one block to copy and send, with the request and app at the top.
func adminBlock(p stepPlan, admin, context string) string {
	if len(p.admin) == 0 {
		return ""
	}
	fence := strings.NewReplacer("```", "'''")
	var b strings.Builder
	b.WriteString("*For " + slackEscape.Replace(admin) + "* (copy and send):\n```\n")
	b.WriteString(slackEscape.Replace(fence.Replace(context)) + "\n")
	for i, s := range p.admin {
		fmt.Fprintf(&b, "%d. %s\n", i+1, slackEscape.Replace(fence.Replace(s.Do)))
		if s.Expect != "" {
			b.WriteString("   Expect: " + slackEscape.Replace(fence.Replace(s.Expect)) + "\n")
		}
	}
	b.WriteString("```")
	return b.String()
}

// testsPart lists what the tests already prove, each with its test.
func testsPart(p stepPlan) string {
	if len(p.tests) == 0 {
		return ""
	}
	lines := []string{"*Covered by tests* (nothing to do):"}
	for _, s := range p.tests {
		lines = append(lines, "• "+slackEscape.Replace(s.Do)+" ("+slackEscape.Replace(s.Test)+")")
	}
	return strings.Join(lines, "\n")
}

// planParts is everything after the head of a check post: the owner's steps, what was left out, the
// admin block and the tests. Old and empty checklists render as they always did.
func planParts(p stepPlan, stored, issueURL, owner, admin, context string) []string {
	if p.empty || p.legacy {
		return stepParts(stored, issueURL)
	}
	out := ownerParts(p, owner)
	for _, s := range []string{omittedNotes(p, owner), adminBlock(p, admin, context), testsPart(p)} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// listParts is a checklist in a "what shipped" answer: the owner's steps and what was left out, with
// a pointer to the thread for the rest.
func listParts(p stepPlan, stored, issueURL, owner, admin string) []string {
	if p.empty || p.legacy {
		return stepParts(stored, issueURL)
	}
	out := ownerParts(p, owner)
	if n := omittedNotes(p, owner); n != "" {
		out = append(out, n)
	}
	var also []string
	if len(p.admin) > 0 {
		also = append(also, countf(len(p.admin), "%d step", "%d steps")+" for "+slackEscape.Replace(admin))
	}
	if len(p.tests) > 0 {
		also = append(also, countf(len(p.tests), "%d step", "%d steps")+" covered by tests")
	}
	if len(also) > 0 {
		out = append(out, "Also in its thread: "+strings.Join(also, ", ")+".")
	}
	return out
}

// notNeededReason says why a request asks the owner for nothing.
func notNeededReason(p stepPlan, admin string) string {
	a := slackEscape.Replace(admin)
	switch {
	case len(p.admin) > 0 && len(p.tests) > 0:
		return "it's host work for " + a + ", and tests cover the rest"
	case len(p.admin) > 0:
		return "it's host work for " + a
	case len(p.tests) > 0:
		return "it's fully covered by tests"
	}
	return "none of its steps were a quick look for you (see below)"
}
