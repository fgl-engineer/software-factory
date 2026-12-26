package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

func TestShippedQuestion(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	// 02:30 UTC on the 24th is still the 23rd in New York: "today" is Phil's day.
	now := time.Date(2026, 12, 24, 2, 30, 0, 0, time.UTC)
	c := &Coordinator{cfg: &config.Config{Timezone: "America/New_York"}, now: func() time.Time { return now }}
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, ny) }
	for in, want := range map[string]struct {
		name     string
		from, to time.Time
	}{
		"hey, what features were shipped today":                   {"today", day(23), time.Time{}},
		"What shipped today?":                                     {"today", day(23), time.Time{}},
		"what shipped":                                            {"today", day(23), time.Time{}},
		"what features were shipped today and how do I test them": {"today", day(23), time.Time{}},
		"What’s shipped yesterday?":                               {"yesterday", day(22), day(23)},
		"what did we ship this week?":                             {"in the last 7 days", now.AddDate(0, 0, -7), time.Time{}},
		"list what merged in the last 3 days":                     {"in the last 3 days", now.AddDate(0, 0, -3), time.Time{}},
		"shipped 7d":                                              {"in the last 7 days", now.AddDate(0, 0, -7), time.Time{}},
	} {
		p, ok := c.shippedQuestion(in)
		if !ok || p.name != want.name || !p.from.Equal(want.from) || !p.to.Equal(want.to) {
			t.Errorf("shippedQuestion(%q) = %+v, %v; want %+v", in, p, ok, want)
		}
	}
	for _, in := range []string{"", "status", "show what shipped today on the dashboard", "ship the new feature today",
		"list shipped orders", "what shipped today?\nAlso add a page for it", "Add a list of what shipped", "what needs checking?"} {
		if _, ok := c.shippedQuestion(in); ok {
			t.Errorf("shippedQuestion(%q) matched", in)
		}
	}
}

func TestToCheckQuestion(t *testing.T) {
	for _, in := range []string{"what needs checking?", "what do I still need to check", "hey, what's not checked yet?", "anything left to check?", "what still needs to be tested?"} {
		if !isToCheckQuestion(in) {
			t.Errorf("isToCheckQuestion(%q) = false", in)
		}
	}
	for _, in := range []string{"", "check the prices page", "what needs checking on the orders page?", "show unchecked cards", "what shipped today?", "list checks"} {
		if isToCheckQuestion(in) {
			t.Errorf("isToCheckQuestion(%q) = true", in)
		}
	}
}

func TestLiveLink(t *testing.T) {
	app := &config.App{Repos: []config.Repo{{Name: "api"}, {Name: "web", LiveURL: "https://shop.example.com/app/"}}}
	for in, want := range map[string]string{
		"https://shop.example.com/app/orders?tab=new": "https://shop.example.com/app/orders?tab=new",
		"https://shop.example.com/app":                "https://shop.example.com/app",
		"https://shop.example.com/apparel":            "",
		"https://shop.example.com.evil.test/app/":     "",
		"https://x@shop.example.com/app/":             "",
		"http://shop.example.com/app/":                "",
		"https://shop.example.com/app/|<!channel>":    "",
		"/orders": "", "": "",
	} {
		if got := liveLink(app, in); got != want {
			t.Errorf("liveLink(%q) = %q, want %q", in, got, want)
		}
	}
	if s := liveAddresses(app); !strings.Contains(s, "web: https://shop.example.com/app/") || strings.Contains(s, "api:") {
		t.Error(s)
	}
	if s := liveAddresses(&config.App{Repos: []config.Repo{{Name: "api"}}}); !strings.Contains(s, "leave every link empty") {
		t.Error(s)
	}
}

func TestTypedCheckReplies(t *testing.T) {
	for _, in := range []string{"works", "it works!", "looks good", "✅", "works great"} {
		if !worksRE.MatchString(in) {
			t.Errorf("worksRE misses %q", in)
		}
	}
	for _, in := range []string{"works on desktop but not mobile", "it works except the total", "does it work?"} {
		if worksRE.MatchString(in) {
			t.Errorf("worksRE matches %q", in)
		}
	}
	for in, want := range map[string]string{"wrong": "", "Something's wrong.": "", "wrong: the total\nis off": "the total\nis off",
		"doesn't work - 500 error": "500 error", "broken": ""} {
		if m := wrongRE.FindStringSubmatch(in); m == nil || m[1] != want {
			t.Errorf("wrongRE(%q) = %q, want %q", in, m, want)
		}
	}
	if wrongRE.MatchString("wrong colour on the button?") {
		t.Error("wrongRE matched a sentence")
	}
}

// checkRun builds any request to a PR with the given steps.
func checkRun(steps []checkStep) func(o claude.Opts) (*claude.Result, error) {
	return func(o claude.Opts) (*claude.Result, error) {
		switch o.Schema {
		case schemaBA:
			return result(RoleBA, baOut{Status: "ready", Message: "- w", Title: "Widgets", Requirements: "# W\n\nR1.", Kind: "feature", EstimateHours: 2}), nil
		case schemaTester:
			return result(RoleTester, testerOut{Status: "ready", Summary: "t", Commands: []TestCommand{{Repo: "app1", Command: "true"}}}), nil
		case schemaEngineer:
			if strings.Contains(o.Prompt, "Now build it") {
				writeNothingToDo(o)
				os.WriteFile(filepath.Join(o.Dir, "app1", "feature.txt"), []byte("x\n"), 0o644)
			}
			return result(RoleEngineer, engOut{Status: "ready", Summary: "ok"}), nil
		case schemaBACheck:
			return result(RoleBA, baCheckOut{Status: "pass", Notes: "ok", EstimateHours: 3, Steps: steps}), nil
		}
		return nil, errors.New("unexpected")
	}
}

// widgetSteps are two steps for the owner. Built from JSON so the fixture carries the owner key once
// checkStep has it (owner steps: R1, R16 keeps old rows without it).
var widgetSteps = stepsJSON(`[{"owner":"owner","do":"Open Widgets & press <New>","expect":"A widget appears","link":"https://app.example.com/widgets"},
	{"owner":"owner","do":"Reload","expect":"It's still there","link":"https://elsewhere.test/x"}]`)

// mergedFlow takes "Add widgets" (thread 100.1, issue 7) to merged and waits for its checklist.
func mergedFlow(t *testing.T, steps []checkStep) (*flowEnv, slackbot.Message) {
	e := newFlow(t, nil, checkRun(steps))
	e.cfg.Apps[0].Repos[0].LiveURL = "https://app.example.com"
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add widgets")
	e.waitPost("gate", inThread("100.1", "Requirements ready"))
	e.c.Action(actApprove, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("pr", inThread("100.1", "PR ready"))
	if n := e.count(inThread("100.1", "Check it")); n != 0 {
		t.Fatal("the checklist was posted before the merge")
	}
	e.c.enqueue(job{kind: "poll"})
	return e, e.waitPost("checklist", inThread("100.1", ":mag: *Check it*"))
}

func (e *flowEnv) check(issue int) runlog.Checklist {
	e.t.Helper()
	k, ok, err := e.rl.Checklist("o/app1", issue)
	if err != nil || !ok {
		e.t.Fatalf("no checklist for #%d: %v", issue, err)
	}
	return k
}

func (e *flowEnv) reacted(want string) bool {
	e.fs.mu.Lock()
	defer e.fs.mu.Unlock()
	return slices.Contains(e.fs.reacts, want)
}

func (e *flowEnv) waitState(issue int, want string) {
	e.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if e.check(issue).State == want {
			return
		}
	}
	e.t.Fatalf("checklist state %q, want %q\n%s", e.check(issue).State, want, e.dump())
}

func TestChecklistWorks(t *testing.T) {
	e, m := mergedFlow(t, widgetSteps)
	for _, want := range []string{"*1.* Open Widgets &amp; press &lt;New&gt; (<https://app.example.com/widgets|open>)\n_You should see:_ A widget appears", "*2.* Reload\n_You should see:_"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("checklist lacks %q:\n%s", want, m.Text)
		}
	}
	if strings.Contains(m.Text, "elsewhere") {
		t.Errorf("a link outside the live address was kept:\n%s", m.Text)
	}
	b, _ := json.Marshal(m.Blocks)
	if len(m.Blocks) < 4 || !strings.Contains(string(b), `"action_id":"check_works"`) || !strings.Contains(string(b), `"action_id":"check_wrong"`) {
		t.Errorf("blocks: %s", b)
	}
	rc := e.waitCall("final check", func(rc runCall) bool { return rc.schema == schemaBACheck })
	if !strings.Contains(rc.prompt, "check_steps") || !strings.Contains(rc.prompt, "app1: https://app.example.com") {
		t.Errorf("final-check prompt: %s", rc.prompt)
	}
	touches := *e.ledgerRow(7).OwnerTouches

	e.c.NewRequest("C1", "U1", "300.1", "hey, what features were shipped today")
	e.waitPost("shipped", inThread("300.1", "*1 request shipped today.* 1 to check"))
	d := e.waitPost("detail", inThread("300.1", "<https://slack/x|Widgets>* (Test), merged "))
	if len(d.Blocks) < 4 || !strings.Contains(d.Text, "A widget appears") {
		t.Errorf("detail: %+v", d)
	}
	if e.count(inThread("300.1", "Opened")) != 0 {
		t.Error("the question opened a request")
	}

	// A restart: merged requests aren't loaded again, and the buttons still work. Pressed twice.
	e.c.mu.Lock()
	e.c.reqs = map[string]*Request{}
	e.c.mu.Unlock()
	e.c.Action(actWorks, "o/app1#7", "U2", "C1", "300.1") // not the owner
	time.Sleep(100 * time.Millisecond)
	if s := e.check(7).State; s != runlog.CheckPending {
		t.Fatalf("a non-owner's press moved it to %q", s)
	}
	e.c.Action(actWorks, "o/app1#7", "U1", "C1", "300.1")
	e.c.Action(actWorks, "o/app1#7", "U1", "C1", "300.1")
	e.waitPost("works", inThread("100.1", "Checked by Phil: it works"))
	e.waitPost("ack where pressed", inThread("300.1", "is marked as working"))
	time.Sleep(200 * time.Millisecond)
	if n := e.count(inThread("100.1", "Checked by Phil")); n != 1 {
		t.Errorf("confirmed %d times", n)
	}
	if !e.reacted("C1/100.1 white_check_mark") {
		t.Errorf("no check mark on the request's message: %v", e.fs.reacts)
	}
	if got := *e.ledgerRow(7).OwnerTouches; got != touches {
		t.Errorf("checking counted as an owner touch: %d -> %d", touches, got)
	}
	e.c.NewRequest("C1", "U1", "400.1", "what needs checking?")
	e.waitPost("none left", inThread("400.1", "Nothing is waiting to be checked."))
	e.c.NewRequest("C1", "U1", "500.1", "what shipped today?")
	e.waitPost("listed as checked", inThread("500.1", ", checked: works"))
}

func TestChecklistWrongOpensAFix(t *testing.T) {
	e, _ := mergedFlow(t, widgetSteps)
	e.c.Reply("C1", "100.1", "U1", "100.5", "nice, can you also add gadgets")
	e.waitPost("ambiguous reply", inThread("100.1", "Reply `works` if it does"))
	if s := e.check(7).State; s != runlog.CheckPending {
		t.Fatalf("state %q after an ambiguous reply", s)
	}
	e.c.Action(actWrong, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("asks what", inThread("100.1", "What's wrong? Reply in this thread"))
	e.c.NewRequest("C1", "U1", "300.1", "what needs checking?")
	e.waitPost("still listed", inThread("300.1", "You marked it as wrong"))

	e.c.Reply("C1", "100.1", "U1", "100.6", "The widget vanishes after a reload")
	e.waitPost("fix opened", inThread("100.1", "Opened <https://slack/x|a request for the fix>"))
	post := e.waitPost("new message", func(m slackbot.Message) bool {
		return m.Channel == "C1" && m.ThreadTS == "" && strings.HasPrefix(m.Text, "Fix: Widgets")
	})
	if !strings.Contains(post.Text, "The widget vanishes after a reload") {
		t.Errorf("fix message: %s", post.Text)
	}
	e.waitCall("analyst reads the fix", func(rc runCall) bool {
		return rc.schema == schemaBA && rc.issue() == "t-8" && strings.Contains(rc.prompt, "vanishes after a reload")
	})
	if k := e.check(7); k.State != runlog.CheckFixing || !strings.HasSuffix(k.Followup, "/issues/8") {
		t.Errorf("checklist: %+v", k)
	}
	// The next reply isn't another fix, and the button says one is open.
	e.c.Action(actWrong, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("already open", inThread("100.1", "A fix is already open for this: https://github.com/o/app1/issues/8"))
	e.c.Reply("C1", "100.1", "U1", "100.7", "thanks")
	e.waitPost("closed", inThread("100.1", "This request is closed"))
}

// A fix that can't be opened says so, and the next reply tries again.
func TestChecklistFixFails(t *testing.T) {
	e, _ := mergedFlow(t, nil)
	e.cfg.Apps[0].Enabled = false
	e.c.Reply("C1", "100.1", "U1", "100.5", "wrong: it's blank")
	e.waitPost("failed", inThread("100.1", "couldn't open a request for the fix"))
	e.waitState(7, runlog.CheckWrong)
	e.cfg.Apps[0].Enabled = true
	e.c.Reply("C1", "100.1", "U1", "100.6", "it's blank")
	e.waitPost("opened", inThread("100.1", "a request for the fix"+">"))
	e.waitState(7, runlog.CheckFixing)
}

// No steps (a final check from before they existed): the buttons still come, with the requirements.
func TestChecklistWithoutSteps(t *testing.T) {
	e, m := mergedFlow(t, nil)
	if !strings.Contains(m.Text, "No steps were written for this one. Compare it with <https://github.com/o/app1/issues/7|the requirements>") || len(m.Blocks) != 3 {
		t.Errorf("checklist: %+v", m)
	}
	e.c.Reply("C1", "100.1", "U1", "100.5", "works!")
	e.waitState(7, runlog.CheckWorks)
}

// Requests merged before checklists existed are listed, and never wait for a check.
func TestShippedBeforeChecklists(t *testing.T) {
	e := newFlow(t, nil, func(claude.Opts) (*claude.Result, error) { return nil, errors.New("no runs") })
	now := e.clk.now()
	add := func(n int, title string, at time.Time) {
		e.rl.AddRequest("t", "o/app1", n, "https://github.com/o/app1/issues/1", title, at)
		e.rl.Merged("o/app1", n, at)
	}
	loc := e.cfg.Location()
	midnight := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
	add(1, "Old one", midnight.Add(-time.Hour))
	e.start()
	e.c.NewRequest("CLOG", "U1", "1.1", "what shipped today?")
	e.waitPost("nothing", func(m slackbot.Message) bool { return m.ThreadTS == "1.1" && m.Text == "Nothing shipped today." })
	e.c.NewRequest("CLOG", "U1", "2.1", "what shipped yesterday?")
	e.waitPost("yesterday", func(m slackbot.Message) bool {
		return m.ThreadTS == "2.1" && strings.Contains(m.Text, "1 request shipped yesterday.* Nothing here is waiting")
	})
	e.waitPost("listed", func(m slackbot.Message) bool { return m.ThreadTS == "2.1" && strings.Contains(m.Text, "|Old one>") })
	if got := e.c.statusReport(context.Background(), 1); strings.Contains(got, "not checked yet") {
		t.Errorf("an old request waits for a check:\n%s", got)
	}
}

// A long week: details are capped, the rest is listed over several messages, and nothing is cut.
func TestShippedLongList(t *testing.T) {
	e := newFlow(t, nil, func(claude.Opts) (*claude.Result, error) { return nil, errors.New("no runs") })
	now := e.clk.now()
	for n := 1; n <= 60; n++ {
		e.rl.AddRequest("t", "o/app1", n, "https://github.com/o/app1/issues/1", strings.Repeat("Long title ", 7), now)
		e.rl.Merged("o/app1", n, now)
		e.rl.AskCheck("o/app1", n, "C1", "9.9", runlog.CheckPending)
	}
	e.c.postToCheck("CLOG", "1.1")
	bullets, detail := 0, 0
	for _, p := range e.fs.snapshot() {
		if len(p.Blocks) > 0 {
			detail++
		}
		if len(p.Text) > 3500 {
			t.Errorf("a %d-character post would be cut", len(p.Text))
		}
		bullets += strings.Count(p.Text, "• ")
	}
	if detail != maxShippedDetail || bullets != 60-maxShippedDetail {
		t.Errorf("%d with steps, %d listed", detail, bullets)
	}
}
