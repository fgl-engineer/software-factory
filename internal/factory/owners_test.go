package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Acceptance tests for "only ask the owner to check what needs their eyes" (R1-R18 of the request).
// Steps come in as JSON so these compile before the change: until checkStep has an owner, the key is
// dropped and the tests fail on behaviour. Made-up data only. Owner names are set to Lead and Ops.

func stepsJSON(js string) []checkStep {
	var s []checkStep
	if err := json.Unmarshal([]byte(js), &s); err != nil {
		panic(err)
	}
	return s
}

// ownerFlow merges "Add widgets" (thread 100.1, issue 7) with the given steps and waits for the post
// that contains wait. live is the app's live address ("" for none). setSteps, if set, replaces the
// saved steps just before the merge (to plant a check saved before owners existed).
func ownerFlow(t *testing.T, js, live, wait, setSteps string) (*flowEnv, slackbot.Message) {
	t.Helper()
	e := newFlow(t, nil, checkRun(stepsJSON(js)))
	e.cfg.StepOwners = []string{"Lead", "Ops"}
	e.cfg.Apps[0].Repos[0].LiveURL = live
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	if setSteps != "" {
		if err := e.rl.SetSteps("o/app1", 7, setSteps); err != nil {
			t.Fatal(err)
		}
	}
	e.c.enqueue(job{kind: "poll"})
	return e, e.waitPost("check post", inThread("100.1", wait))
}

const live = "https://app.example.com"

func hasActions(m slackbot.Message) bool {
	b, _ := json.Marshal(m.Blocks)
	return strings.Contains(string(b), `"action_id":"check_works"`) && strings.Contains(string(b), `"action_id":"check_wrong"`)
}

// R1, R3, R5, R9, R10: one step of each owner; labelled groups; buttons.
func TestOwnerGroupsInPost(t *testing.T) {
	e, m := ownerFlow(t, `[
	 {"owner":"owner","do":"Open the Widgets page","expect":"A widget is listed","link":"https://app.example.com/widgets","test":"","changes":"","undo":""},
	 {"owner":"admin","do":"Check the nightly job ran: journalctl -u widgets","expect":"A line saying done","link":"","test":"","changes":"","undo":""},
	 {"owner":"tests","do":"Widgets are sorted by name","expect":"sorted","link":"","test":"TestWidgetSort","changes":"","undo":""}]`,
		live, ":mag: *Check it* once it's live:", "")
	for _, want := range []string{
		"*For Lead:*",
		"*1.* Open the Widgets page (<https://app.example.com/widgets|open>)\n_You should see:_ A widget is listed",
		"*For Ops* (copy and send):",
		"```",
		"Request: Widgets (o/app1#7), app: Test",
		"journalctl -u widgets",
		"*Covered by tests*",
		"(TestWidgetSort)",
	} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("post lacks %q:\n%s", want, m.Text)
		}
	}
	if i, j := strings.Index(m.Text, "*For Lead:*"), strings.Index(m.Text, "journalctl"); j < i {
		t.Errorf("the admin step comes before the owner's group:\n%s", m.Text)
	}
	if strings.Contains(before(m.Text, "*For Ops*"), "journalctl") {
		t.Errorf("a host command is in the owner's part:\n%s", m.Text)
	}
	if !hasActions(m) {
		t.Errorf("no Works / Something's wrong buttons: %+v", m.Blocks)
	}
	// R1: stored with its owner.
	k := e.check(7)
	for _, want := range []string{`"owner":"owner"`, `"owner":"admin"`, `"owner":"tests"`, `"test":"TestWidgetSort"`} {
		if !strings.Contains(k.Steps, want) {
			t.Errorf("saved steps lack %s: %s", want, k.Steps)
		}
	}
	if k.State != runlog.CheckPending {
		t.Errorf("state %q", k.State)
	}
}

// R5: no live address: no link, and the step still names the page.
func TestOwnerStepWithoutLiveAddress(t *testing.T) {
	_, m := ownerFlow(t, `[{"owner":"owner","do":"Open the Widgets page","expect":"A widget is listed","link":"https://app.example.com/widgets","test":"","changes":"","undo":""}]`,
		"", ":mag: *Check it*", "")
	if strings.Contains(m.Text, "|open>") || !strings.Contains(m.Text, "Open the Widgets page") || !strings.Contains(m.Text, "_You should see:_ A widget is listed") {
		t.Errorf("post:\n%s", m.Text)
	}
}

// R4: five steps for the owner: the first three, in order; the thread says two were left out.
func TestOwnerStepsCappedAtThree(t *testing.T) {
	var items []string
	for _, n := range []string{"One", "Two", "Three", "Four", "Five"} {
		items = append(items, `{"owner":"owner","do":"Open page `+n+`","expect":"Page `+n+` loads","link":"","test":"","changes":"","undo":""}`)
	}
	_, m := ownerFlow(t, "["+strings.Join(items, ",")+"]", live, ":mag: *Check it*", "")
	for _, want := range []string{"Open page One", "Open page Two", "Open page Three", "2 more steps for Lead were left out"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("post lacks %q:\n%s", want, m.Text)
		}
	}
	if strings.Contains(m.Text, "Open page Four") || strings.Contains(m.Text, "Open page Five") {
		t.Errorf("steps past the third were shown:\n%s", m.Text)
	}
	if !(strings.Index(m.Text, "page One") < strings.Index(m.Text, "page Two") && strings.Index(m.Text, "page Two") < strings.Index(m.Text, "page Three")) {
		t.Errorf("steps out of order:\n%s", m.Text)
	}
	if !hasActions(m) {
		t.Error("no buttons")
	}
}

// R2, R11: no owner, an unknown owner, and a tests step with no test are never the owner's.
func TestUnownedStepsAreLeftOut(t *testing.T) {
	_, m := ownerFlow(t, `[
	 {"owner":"owner","do":"Open the Widgets page","expect":"A widget is listed","link":"","test":"","changes":"","undo":""},
	 {"owner":"","do":"Open the Gadgets page","expect":"Gadgets","link":"","test":"","changes":"","undo":""},
	 {"owner":"somebody","do":"Open the Sprockets page","expect":"Sprockets","link":"","test":"","changes":"","undo":""},
	 {"owner":"tests","do":"Sorting works","expect":"sorted","link":"","test":"","changes":"","undo":""}]`,
		live, ":mag: *Check it*", "")
	for _, gone := range []string{"Gadgets page", "Sprockets page", "Sorting works"} {
		if strings.Contains(m.Text, gone) {
			t.Errorf("%q was shown:\n%s", gone, m.Text)
		}
	}
	if !strings.Contains(m.Text, "3 steps were left out because nobody owns them") {
		t.Errorf("no count of left-out steps:\n%s", m.Text)
	}
	if strings.Contains(m.Text, "*Covered by tests*") {
		t.Errorf("a tests step with no test was listed as covered:\n%s", m.Text)
	}
	one := ownerFlowText(t, `[{"owner":"owner","do":"Open the Widgets page","expect":"ok","link":"","test":"","changes":"","undo":""},{"owner":"somebody","do":"Open the Gadgets page","expect":"ok","link":"","test":"","changes":"","undo":""}]`)
	if !strings.Contains(one, "1 step was left out because nobody owns it") {
		t.Errorf("singular message:\n%s", one)
	}
}

func ownerFlowText(t *testing.T, js string) string {
	_, m := ownerFlow(t, js, live, ":mag: *Check it*", "")
	return m.Text
}

// R6, R8: commands, API paths, files, hosts and setup are not the owner's. Host work goes to the admin
// block; the rest is counted as left out. "once it deploys" is fine.
func TestOwnerStepsWithCommandsAreNotShown(t *testing.T) {
	_, m := ownerFlow(t, `[
	 {"owner":"owner","do":"Open the Orders page once it deploys","expect":"Orders are listed","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Run `+"`systemctl status widgets`"+` and read it","expect":"It is active","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Look at the response of GET /api/orders","expect":"A list","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Open settings and read config.yaml","expect":"It has the new key","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Apply the migration on the server","expect":"It finishes","link":"","test":"","changes":"","undo":""}]`,
		live, ":mag: *Check it*", "")
	head := before(m.Text, "*For Ops*")
	if !strings.Contains(head, "Open the Orders page once it deploys") {
		t.Errorf("a plain page step was dropped:\n%s", m.Text)
	}
	for _, bad := range []string{"systemctl", "/api/orders", "config.yaml", "migration"} {
		if strings.Contains(head, bad) {
			t.Errorf("%q reached the owner's part:\n%s", bad, head)
		}
	}
	admin := after(m.Text, "*For Ops*")
	for _, want := range []string{"systemctl status widgets", "Apply the migration"} {
		if !strings.Contains(admin, want) {
			t.Errorf("host step %q is not in the admin block:\n%s", want, admin)
		}
	}
	if strings.Contains(admin, "/api/orders") || strings.Contains(admin, "config.yaml") {
		t.Errorf("non-host steps went to the admin:\n%s", admin)
	}
	if !strings.Contains(m.Text, "2 steps were left out because nobody owns them") {
		t.Errorf("no count:\n%s", m.Text)
	}
}

// R7: a step that changes real data needs the change stated first and an undo.
func TestOwnerStepsThatChangeData(t *testing.T) {
	_, m := ownerFlow(t, `[
	 {"owner":"owner","do":"Change the price of the first card to $5","expect":"The price shows $5","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Edit the quantity of the first listing","expect":"The quantity shows 2","link":"","test":"","changes":"","undo":""},
	 {"owner":"owner","do":"Raise the price of the Widget card","expect":"The Widget card shows $6","link":"","test":"","changes":"The price of the Widget card","undo":"Set it back to $5 on the same page"}]`,
		live, ":mag: *Check it*", "")
	if strings.Contains(m.Text, "first card") || strings.Contains(m.Text, "first listing") {
		t.Errorf("an unsafe step was shown:\n%s", m.Text)
	}
	if !strings.Contains(m.Text, "2 steps for Lead were left out") && !strings.Contains(m.Text, "step for Lead was left out because it changes real data") {
		t.Errorf("no note about the data-changing steps:\n%s", m.Text)
	}
	i, j, k := strings.Index(m.Text, "This changes real data"), strings.Index(m.Text, "To undo"), strings.Index(m.Text, "Raise the price of the Widget card")
	if i < 0 || j < 0 || k < 0 || !(i < k && j < k+len("Raise the price of the Widget card")+400) || i > k {
		t.Errorf("the change is not stated before the action, or has no undo:\n%s", m.Text)
	}
	if !strings.Contains(m.Text, "Set it back to $5") {
		t.Errorf("no undo:\n%s", m.Text)
	}
}

// R12, R13, R14, R15: nothing for the owner. No buttons, not listed, never "checked".
func TestNothingForOwnerToCheck(t *testing.T) {
	for name, tc := range map[string]struct{ js, reason string }{
		"admin only": {`[{"owner":"admin","do":"Restart the nightly job","expect":"It runs at 08:00","link":"","test":"","changes":"","undo":""}]`, "host work for Ops"},
		"tests only": {`[{"owner":"tests","do":"Sorting works","expect":"sorted","link":"","test":"TestSort","changes":"","undo":""}]`, "covered by tests"},
		"both": {`[{"owner":"admin","do":"Restart the job","expect":"ok","link":"","test":"","changes":"","undo":""},
			{"owner":"tests","do":"Sorting works","expect":"sorted","link":"","test":"TestSort","changes":"","undo":""}]`, "host work for Ops"},
	} {
		t.Run(name, func(t *testing.T) {
			e, m := ownerFlow(t, tc.js, live, "Nothing for Phil to check", "")
			if !strings.Contains(m.Text, tc.reason) {
				t.Errorf("no reason %q:\n%s", tc.reason, m.Text)
			}
			if name != "tests only" && !strings.Contains(m.Text, "Request: Widgets (o/app1#7), app: Test") {
				t.Errorf("no admin block:\n%s", m.Text)
			}
			if name != "admin only" && !strings.Contains(m.Text, "(TestSort)") {
				t.Errorf("no covered-by-tests list:\n%s", m.Text)
			}
			for _, p := range e.fs.snapshot() {
				if p.ThreadTS == "100.1" && (hasActions(p) || strings.Contains(p.Text, ":mag: *Check it*")) {
					t.Errorf("asked for a check: %+v", p)
				}
			}
			e.waitState(7, "not_needed")

			e.c.NewRequest("C1", "U1", "400.1", "what needs checking?")
			e.waitPost("nothing waiting", inThread("400.1", "Nothing is waiting to be checked."))
			e.c.NewRequest("C1", "U1", "500.1", "what shipped today?")
			e.waitPost("no check needed", inThread("500.1", ", no check needed"))

			// A typed "works" and a stray button press don't mark it.
			e.c.Reply("C1", "100.1", "U1", "100.9", "works")
			e.c.Action(actWorks, "o/app1#7", "U1", "C1", "100.1")
			e.c.Action(actWrong, "o/app1#7", "U1", "C1", "100.1")
			if e.check(7).State != "not_needed" {
				t.Fatalf("state moved to %q", e.check(7).State)
			}
			if e.reacted("C1/100.1 white_check_mark") || e.count(inThread("100.1", "Checked by Phil")) != 0 {
				t.Errorf("marked as checked: %v", e.fs.reacts)
			}
			if b, _ := os.ReadFile(e.ghLog); strings.Contains(string(b), "Checked live") {
				t.Errorf("a GitHub comment said it was checked:\n%s", b)
			}
		})
	}
}

// R14: "no check needed" is its own note; merged-before-checks keeps an empty one.
func TestCheckNoteNotNeeded(t *testing.T) {
	if got := checkNote("not_needed"); got != ", no check needed" {
		t.Errorf("checkNote(not_needed) = %q", got)
	}
	if got := checkNote(runlog.CheckNone); got != "" {
		t.Errorf("checkNote(none) = %q", got)
	}
	if got := checkNote(runlog.CheckPending); got != ", not checked yet" {
		t.Errorf("checkNote(pending) = %q", got)
	}
}

// R16: a check saved before owners existed reads exactly as before, and keeps waiting. Five steps are
// not trimmed, and none is regrouped.
func TestLegacyCheckUnchanged(t *testing.T) {
	legacy := `[{"do":"Open Widgets & press <New>","expect":"A widget appears","link":"https://app.example.com/widgets"},
	 {"do":"Reload","expect":"It's still there"},{"do":"Open Gadgets","expect":"Gadgets"},
	 {"do":"Open Sprockets","expect":"Sprockets"},{"do":"Open the logs and run ` + "`tail -f app.log`" + `","expect":"Lines"}]`
	e, m := ownerFlow(t, `[{"owner":"owner","do":"x","expect":"y","link":"","test":"","changes":"","undo":""}]`, live, ":mag: *Check it*", legacy)
	for _, want := range []string{
		":mag: *Check it* once it's live:",
		"*1.* Open Widgets &amp; press &lt;New&gt; (<https://app.example.com/widgets|open>)\n_You should see:_ A widget appears",
		"*2.* Reload\n_You should see:_ It's still there",
		"*5.* Open the logs and run `tail -f app.log`\n_You should see:_ Lines",
	} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("legacy post lacks %q:\n%s", want, m.Text)
		}
	}
	for _, not := range []string{"For Lead", "For Ops", "left out", "Covered by tests", "```"} {
		if strings.Contains(m.Text, not) {
			t.Errorf("legacy post has %q:\n%s", not, m.Text)
		}
	}
	if !hasActions(m) {
		t.Error("no buttons")
	}
	if e.check(7).State != runlog.CheckPending {
		t.Errorf("state %q", e.check(7).State)
	}
	e.c.NewRequest("C1", "U1", "400.1", "what needs checking?")
	e.waitPost("listed", func(p slackbot.Message) bool {
		return p.ThreadTS == "400.1" && strings.Contains(p.Text, "*5.* Open the logs") && !strings.Contains(p.Text, "left out")
	})
	// R17: it can still be answered.
	e.c.Reply("C1", "100.1", "U1", "100.5", "works")
	e.waitState(7, runlog.CheckWorks)
	e.waitPost("checked", inThread("100.1", "Checked by Phil: it works"))
}

// R17: a typed "wrong: ..." on a new-format check opens a fix as before.
func TestOwnerCheckWrongStillOpensAFix(t *testing.T) {
	e, _ := ownerFlow(t, `[{"owner":"owner","do":"Open the Widgets page","expect":"A widget is listed","link":"","test":"","changes":"","undo":""}]`, live, ":mag: *Check it*", "")
	e.c.Reply("C1", "100.1", "U1", "100.6", "wrong: the widget vanishes")
	e.waitPost("fix opened", inThread("100.1", "Opened <https://slack/x|a request for the fix>"))
	e.waitState(7, runlog.CheckFixing)
}

// R18: the analyst's prompt names the owners and the rules; the schema requires the new fields.
func TestFinalCheckPromptAndSchema(t *testing.T) {
	e, _ := ownerFlow(t, `[{"owner":"owner","do":"Open the Widgets page","expect":"A widget is listed","link":"","test":"","changes":"","undo":""}]`, live, ":mag: *Check it*", "")
	rc := e.waitCall("final check", func(rc runCall) bool { return rc.schema == schemaBACheck })
	for _, want := range []string{"Lead", "Ops", "3", "After merging", "test", "check_steps"} {
		if !strings.Contains(rc.prompt, want) {
			t.Errorf("final-check prompt lacks %q:\n%s", want, rc.prompt)
		}
	}
	for name, schema := range map[string]string{"schemaBACheck": schemaBACheck, "schemaBACheckRouting": schemaBACheckRouting} {
		var s struct {
			Properties struct {
				Steps struct {
					Items struct {
						Properties map[string]struct {
							Enum []string `json:"enum"`
						} `json:"properties"`
						Required []string `json:"required"`
					} `json:"items"`
				} `json:"check_steps"`
			} `json:"properties"`
		}
		if err := json.Unmarshal([]byte(schema), &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		it := s.Properties.Steps.Items
		for _, f := range []string{"owner", "test", "changes", "undo"} {
			if _, ok := it.Properties[f]; !ok {
				t.Errorf("%s: no %q property", name, f)
			}
			found := false
			for _, r := range it.Required {
				found = found || r == f
			}
			if !found {
				t.Errorf("%s: %q is not required", name, f)
			}
		}
		if got := strings.Join(it.Properties["owner"].Enum, ","); got != "owner,admin,tests" {
			t.Errorf("%s: owner enum %q", name, got)
		}
	}
}

// R18: the analyst's role text describes the rules.
func TestAnalystRoleTextHasOwnerRules(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "roles", "business-analyst.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"owner", "admin", "tests", "After merging", "at most 3", "changes", "undo"} {
		if !strings.Contains(s, want) {
			t.Errorf("roles/business-analyst.md lacks %q", want)
		}
	}
	if strings.Contains(s, "1 to 6 steps") || strings.Contains(s, "give one\n  step that shows the app still works") {
		t.Error("the old check-everything rules are still in the role text")
	}
}

// before and after split at sep without panicking when it is missing (the whole text is returned
// before, and "" after, so the assertions report what is missing).
func before(s, sep string) string {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i]
	}
	return s
}

func after(s, sep string) string {
	if i := strings.Index(s, sep); i >= 0 {
		return s[i:]
	}
	return ""
}
