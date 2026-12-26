package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Acceptance tests for choosing what runs next (R1-R13). Numbers refer to requirements.md.

// --- parsing (R5, R11) ---

func TestIsQueueCommand(t *testing.T) {
	for in, want := range map[string]bool{
		"queue": true, "Queue.": true, "QUEUE!": true, " queue ": true,
		"queue this up": false, "the queue": false, "queues": false, "": false, "status": false,
	} {
		if got := isQueueCommand(in); got != want {
			t.Errorf("R6: isQueueCommand(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestPriorityLine(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"high", "Add an export\nPriority: high", "high"},
		{"bold and upper", "Add an export\n**priority:** LOW", "low"},
		{"normal", "Add an export\nPriority: normal", ""},
		{"unreadable is ignored", "Add an export\nPriority: urgent", ""},
		{"no line", "Add an export, high priority please", ""},
		{"first readable line wins", "x\nPriority: urgent\nPriority: low", "low"},
		{"trailing dot", "x\nPriority: high.", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := priorityLine(tc.text); got != tc.want {
				t.Errorf("R11: priorityLine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParsePlanPriority(t *testing.T) {
	const plan = "Plan: Big thing\nPriority: high\n\nPart 1: First\nDo first.\n\n" +
		"Part 2: Second\nPriority: low\nAfter: 1\nDo second.\n\n" +
		"Part 3: Third\nAfter: 1\nPriority: low\nDo third.\n\nPart 4: Fourth\nDo fourth.\nPriority: low\nmore"
	_, p, ok, err := parsePlan("o/r", plan)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p.Priority != "high" {
		t.Errorf("R11: plan default = %q, want high", p.Priority)
	}
	var got []string
	for _, f := range p.Features {
		got = append(got, f.Priority)
	}
	if want := []string{"", "low", "low", ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("R11: part levels = %q, want %q", got, want)
	}
	if !strings.Contains(p.Features[3].Request, "Priority: low") {
		t.Errorf("R11: a Priority line after the part's text started belongs to the text: %q", p.Features[3].Request)
	}
	if len(p.Features[1].After) != 1 || p.Features[1].After[0] != 1 {
		t.Errorf("R11: After beside Priority lost: %+v", p.Features[1])
	}
	if strings.Contains(p.Features[1].Request, "Priority") {
		t.Errorf("R11: the Priority line leaked into the part text: %q", p.Features[1].Request)
	}
	_, p, _, err = parsePlan("o/r", "Plan: x\n\nPart 1: A\nDo a.\n\nPart 2: B\nDo b.")
	if err != nil || p.Priority != "" || p.Features[0].Priority != "" || p.Features[1].Priority != "" {
		t.Errorf("R11: a plan without Priority lines is normal: %+v %v", p, err)
	}
}

func TestParsePlanPriorityErrors(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"above part 1", "Plan: x\nPriority: urgent\n\nPart 1: A\nDo a.\n\nPart 2: B\nDo b.", "urgent"},
		{"in a part", "Plan: x\n\nPart 1: A\nDo a.\n\nPart 2: B\nPriority: urgent\nDo b.", "part 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, ok, err := parsePlan("o/r", tc.text)
			if !ok || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("R11: ok=%v err=%v, want an error naming %q", ok, err, tc.want)
			}
		})
	}
}

// --- order (R1-R4, R7) ---

type prioEnv struct {
	*flowEnv
	gate    chan struct{}
	started chan struct{}
	once    sync.Once
	seq     int
}

func (p *prioEnv) release() { p.once.Do(func() { close(p.gate) }) }

// newPrio sets up n recovered requests "Item 1".."Item n" (thread "k0.1", issue 3+k, so analyst
// calls show as t-<3+k>), each with a saved analyst job whose id is k. When gated, the first analyst
// run blocks until release, so the other jobs sit queued behind a running step.
func newPrio(t *testing.T, n int, gated bool, st func(*savedState)) *prioEnv {
	t.Helper()
	p := &prioEnv{gate: make(chan struct{}), started: make(chan struct{})}
	var first sync.Once
	var open []openIssue
	state := savedState{}
	for k := 1; k <= n; k++ {
		open = append(open, recovered(3+k, fmt.Sprintf("%d0.1", k), fmt.Sprintf("Item %d", k), "requirements"))
		state.Jobs = append(state.Jobs, savedJob{ID: int64(k), Kind: "ba", Key: fmt.Sprintf("o/app1#%d", 3+k), Text: "Go."})
	}
	if st != nil {
		st(&state)
	}
	p.flowEnv = newFlow(t, open, func(o claude.Opts) (*claude.Result, error) {
		first.Do(func() {
			close(p.started)
			if gated {
				<-p.gate
			}
		})
		return quietRun(o)
	})
	if !gated {
		p.release()
	}
	p.writeState(state)
	return p
}

func (p *prioEnv) begin() {
	p.start()
	p.t.Cleanup(p.release)
	if p.t.Failed() {
		return
	}
	select {
	case <-p.started:
	case <-time.After(20 * time.Second):
		p.t.Fatalf("no job started\n%s", p.dump())
	}
}

func (p *prioEnv) thread(k int) string { return fmt.Sprintf("%d0.1", k) }

func (p *prioEnv) say(k int, text string) {
	p.t.Helper()
	p.seq++
	p.c.Reply("C1", p.thread(k), "U1", fmt.Sprintf("%d0.%d", k, 10+p.seq), text)
}

// order waits for want runs in total and checks which request each was for.
func (p *prioEnv) order(want ...int) {
	p.t.Helper()
	p.release()
	p.waitFor(fmt.Sprintf("want %d runs", len(want)), func() bool { return len(p.snapshotCalls()) >= len(want) })
	p.quiet("after the last run", len(want))
	var got, exp []string
	for _, rc := range p.snapshotCalls() {
		got = append(got, rc.issue())
	}
	for _, k := range want {
		exp = append(exp, fmt.Sprintf("t-%d", 3+k))
	}
	if !reflect.DeepEqual(got, exp) {
		p.t.Errorf("run order = %v, want %v\n%s", got, exp, p.dump())
	}
}

func (p *prioEnv) req(k int) *Request { return p.waitReq(p.thread(k)) }

func (e *flowEnv) levelOf(r *Request) string {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	return r.Priority
}

func (e *flowEnv) nextOf(r *Request) int64 {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	return r.next
}

// R2, R7: `next` on the fifth request while the first runs: the first isn't interrupted, the
// fifth runs right after it, then the rest in arrival order.
func TestNextRunsBeforeQueue(t *testing.T) {
	for _, reply := range []string{"next", "Next.", "NEXT!"} {
		t.Run(reply, func(t *testing.T) {
			p := newPrio(t, 5, true, nil)
			p.begin()
			p.req(5)
			p.say(5, reply)
			p.waitPost("confirmation", inThread(p.thread(5), "Moved up"))
			p.order(1, 5, 2, 3, 4)
			if n := p.count(inThread(p.thread(1), "Which one?")); n != 1 {
				t.Errorf("R7: the running step's answer was posted %d times, want 1", n)
			}
			if n := p.nextOf(p.req(5)); n != 0 {
				t.Errorf("R3: next not cleared after use: %d", n)
			}
		})
	}
}

// R2: the most recent `next` runs first.
func TestMostRecentNextFirst(t *testing.T) {
	p := newPrio(t, 4, true, nil)
	p.begin()
	p.req(4)
	p.say(2, "next")
	p.waitPost("first next", inThread(p.thread(2), "Moved up"))
	p.say(3, "next")
	p.waitPost("second next", inThread(p.thread(3), "Moved up"))
	p.order(1, 3, 2, 4)
}

// R3: `next` moves one step only: a request's second queued job stays in its place.
func TestNextMovesOneStep(t *testing.T) {
	p := newPrio(t, 3, true, nil)
	p.begin()
	p.req(3)
	p.say(3, "Use the sold date") // a second job for request 3, queued last
	p.say(3, "next")
	p.waitPost("confirmation", inThread(p.thread(3), "Moved up"))
	p.order(1, 3, 2, 3)
}

// R1, R4: a level reply is confirmed, applies to steps already queued, and keeps arrival order
// within a level.
func TestPriorityOrder(t *testing.T) {
	p := newPrio(t, 5, true, nil) // 1 runs; 2 normal, 3 high, 4 low, 5 high
	p.begin()
	p.req(5)
	p.say(3, "high priority")
	c := p.waitPost("confirmation", inThread(p.thread(3), "high"))
	if !strings.Contains(strings.ToLower(c.Text), "priority") {
		t.Errorf("R4: confirmation: %s", c.Text)
	}
	p.say(4, "Low Priority.")
	p.waitPost("low confirmation", inThread(p.thread(4), "low"))
	p.say(5, "high priority!")
	p.waitPost("second high", inThread(p.thread(5), "high"))
	if l := p.levelOf(p.req(3)); l != "high" {
		t.Errorf("R4: level = %q", l)
	}
	p.order(1, 3, 5, 2, 4)
}

// R4: back to normal.
func TestNormalPriorityResets(t *testing.T) {
	p := newPrio(t, 3, true, nil)
	p.begin()
	p.req(3)
	p.say(3, "high priority")
	p.waitPost("high", inThread(p.thread(3), "high"))
	p.say(3, "normal priority")
	p.waitFor("level back to normal", func() bool { return p.levelOf(p.req(3)) == "" })
	p.order(1, 2, 3)
}

// R3: `next` for a request with no queued step is remembered, said so, applies to the step queued
// next, and only once.
func TestNextRemembered(t *testing.T) {
	p := newPrio(t, 5, true, func(st *savedState) { st.Jobs = st.Jobs[:4] }) // request 5 has no job
	p.begin()
	p.req(5)
	p.say(5, "next")
	c := p.waitPost("noted", inThread(p.thread(5), "next one"))
	if !strings.Contains(strings.ToLower(c.Text), "applies to the next one") {
		t.Errorf("R3: reply: %s", c.Text)
	}
	if p.nextOf(p.req(5)) == 0 {
		t.Error("R3: next not remembered")
	}
	p.say(5, "Use the sold date") // answers the analyst: queues its step, last in arrival order
	p.order(1, 5, 2, 3, 4)
	if n := p.nextOf(p.req(5)); n != 0 {
		t.Errorf("R3: next not cleared after use: %d", n)
	}
}

// R5: replies that only contain the words are ordinary replies.
func TestOrdinaryRepliesUnaffected(t *testing.T) {
	p := newPrio(t, 4, true, nil)
	p.begin()
	p.req(4)
	p.say(3, "I think the next step should be smaller")
	p.say(4, "high priority please look at this")
	p.order(1, 2, 3, 4, 3, 4) // each became an answer for the analyst, queued last
	if n := p.count(func(m slackbot.Message) bool {
		l := strings.ToLower(m.Text)
		return strings.Contains(l, "moved up") || strings.Contains(l, "priority:")
	}); n != 0 {
		t.Errorf("R5: a command confirmation was posted:\n%s", p.dump())
	}
	if p.levelOf(p.req(4)) != "" || p.nextOf(p.req(3)) != 0 {
		t.Error("R5: level or next changed")
	}
}

// R1, R10: the level stays with the request: a later step of a high request runs before normal ones.
func TestPriorityKeptForLaterSteps(t *testing.T) {
	p := newPrio(t, 3, true, nil)
	p.begin()
	p.req(3)
	p.say(3, "high priority")
	p.waitPost("high", inThread(p.thread(3), "high"))
	p.say(2, "answer two")
	p.say(3, "answer three") // a new step for request 3, queued after request 2's
	p.order(1, 3, 3, 2, 2)
}

// --- persistence and pause (R9) ---

// R9: levels and next marks are saved, including for requests with and without jobs.
func TestPriorityPersisted(t *testing.T) {
	p := newPrio(t, 4, true, func(st *savedState) { st.Jobs = st.Jobs[:3] })
	p.begin()
	p.req(4)
	p.say(3, "next")
	p.waitPost("next", inThread(p.thread(3), "Moved up"))
	p.say(2, "high priority")
	p.waitPost("high", inThread(p.thread(2), "high"))
	p.say(4, "low priority")
	p.waitPost("low", inThread(p.thread(4), "low"))
	var st savedState
	b, _ := os.ReadFile(p.c.stateFile())
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Requests["o/app1#6"].Next == 0 || st.Requests["o/app1#5"].Priority != "high" || st.Requests["o/app1#7"].Priority != "low" {
		t.Errorf("R9: saved requests: %+v\n%s", st.Requests, b)
	}
}

// R9: after a restart the saved levels and marks decide the order.
func TestRestartKeepsPriorityAndNext(t *testing.T) {
	p := newPrio(t, 5, false, func(st *savedState) {
		st.Requests = map[string]savedRequest{"o/app1#8": {Next: 5}, "o/app1#6": {Priority: "high"}, "o/app1#5": {Priority: "low"}}
	})
	p.begin()
	p.order(5, 3, 1, 4, 2)
}

// R9: a saved queue from before this change loads as normal, in its saved order.
func TestOldQueueFileKeepsOrder(t *testing.T) {
	p := newPrio(t, 4, false, nil)
	p.begin()
	p.order(1, 2, 3, 4)
	var raw map[string]any
	b, _ := os.ReadFile(p.c.stateFile())
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if r, has := raw["requests"]; has && len(r.(map[string]any)) != 0 {
		t.Errorf("R9: nothing to save for normal requests with no mark: %v", r)
	}
}

// R9: held jobs resume in `next` / level order, not arrival order, and the step that hit the limit
// does not jump ahead; the `queue` answer shows the pause (R6).
func TestPauseResumesInPriorityOrder(t *testing.T) {
	var limitAt time.Time
	var clk *fakeClock
	var once sync.Once
	open := []openIssue{}
	state := savedState{}
	for k := 1; k <= 5; k++ {
		open = append(open, recovered(3+k, fmt.Sprintf("%d0.1", k), fmt.Sprintf("Item %d", k), "requirements"))
		state.Jobs = append(state.Jobs, savedJob{ID: int64(k), Kind: "ba", Key: fmt.Sprintf("o/app1#%d", 3+k), Text: "Go."})
	}
	e := newFlow(t, open, func(o claude.Opts) (*claude.Result, error) {
		hit := false
		once.Do(func() { hit = true })
		if hit {
			return limitRun("Claude AI usage limit reached|" + itoa(limitAt.Unix()))
		}
		return quietRun(o)
	})
	clk = e.clk
	limitAt = clk.now().Add(2 * time.Hour)
	resume := limitAt.Add(time.Minute)
	clock := resume.Local().Format("15:04")
	e.writeState(state)
	e.start()
	e.waitPost("pause", pausePost("10.1"))
	clk.waitTimers(t, 1)
	e.waitReq("50.1")
	e.c.Reply("C1", "50.1", "U1", "50.2", "next")
	e.waitPost("next while paused", inThread("50.1", "Moved up"))
	e.c.Reply("C1", "30.1", "U1", "30.2", "high priority")
	e.waitPost("high while paused", inThread("30.1", "high"))
	e.c.NewRequest("C1", "U1", "300.1", "queue")
	q := e.waitPost("queue answer", inThread("300.1", "Queue"))
	low := strings.ToLower(q.Text)
	if !strings.Contains(low, "paused") || !strings.Contains(q.Text, clock) {
		t.Errorf("R6: queue answer lacks the pause or the resume time %q:\n%s", clock, q.Text)
	}
	i5, i3, i1 := strings.Index(q.Text, "Item 5"), strings.Index(q.Text, "Item 3"), strings.Index(q.Text, "Item 1")
	if !(i5 >= 0 && i5 < i3 && i3 < i1) {
		t.Errorf("R6/R9: held jobs not listed in run order (next, high, then the interrupted one):\n%s", q.Text)
	}
	if n := len(e.snapshotCalls()); n != 1 {
		t.Fatalf("%d runs during the pause", n)
	}
	clk.set(resume.Add(time.Minute))
	clk.fire()
	e.waitFor("all ran", func() bool { return len(e.snapshotCalls()) >= 6 })
	var got []string
	for _, rc := range e.snapshotCalls()[1:] {
		got = append(got, rc.issue())
	}
	if want := []string{"t-8", "t-6", "t-4", "t-5", "t-7"}; !reflect.DeepEqual(got, want) {
		t.Errorf("R9: order after resume = %v, want %v", got, want)
	}
}

// --- waiting requests (R8) ---

func TestNextOnWaitingRequest(t *testing.T) {
	e := newFlow(t, nil, ask)
	e.dep(3, "Prices")
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nAfter: #3")
	e.waitPost("opened", inThread("100.1", "It waits for"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "next")
	p := e.waitPost("what it waits for", inThread("100.1", "moved up")) // "#3" alone also matches the "Opened" post
	if !strings.Contains(p.Text, "Prices") || !strings.Contains(strings.ToLower(p.Text), "moved up") {
		t.Errorf("R8: reply should name the request and ask about moving it up: %s", p.Text)
	}
	e.quiet("nothing starts", 0)
	r := e.waitReq("100.1")
	if e.nextOf(r) == 0 {
		t.Error("R8: next not remembered")
	}
	e.merge(3)
	e.waitPost("started", inThread("100.1", "This request starts now"))
	e.waitPost("read", inThread("100.1", "Which page?"))
	e.waitFor("next used", func() bool { return e.nextOf(r) == 0 })
}

// --- `queue` (R6) ---

func TestQueueAnswer(t *testing.T) {
	p := newPrio(t, 4, true, nil)
	p.dep(3, "Prices")
	p.begin()
	p.c.NewRequest("C1", "U1", "100.1", "Add W\nAfter: #3\nPriority: low")
	p.waitPost("waiting opened", inThread("100.1", "It waits for"))
	if l := p.levelOf(p.waitReq("100.1")); l != "low" {
		t.Errorf("R11: Priority line in a new request: level %q", l)
	}
	p.say(4, "next")
	p.waitPost("next", inThread(p.thread(4), "Moved up"))
	p.say(3, "high priority")
	p.waitPost("high", inThread(p.thread(3), "high"))
	p.c.NewRequest("C1", "U1", "300.1", "queue")
	a := p.waitPost("queue answer", inThread("300.1", "Queue"))
	text := a.Text
	run, que, wait := strings.Index(text, "Running now"), strings.Index(text, "Queued"), strings.Index(text, "Waiting for other requests")
	if !(run >= 0 && run < que && que < wait) {
		t.Fatalf("R6: sections missing or out of order:\n%s", text)
	}
	if r := text[run:que]; !strings.Contains(r, "Item 1") || !strings.Contains(strings.ToLower(r), "business analyst") {
		t.Errorf("R6: running section: %s", r)
	}
	qs := text[que:wait]
	i4, i3, i2 := strings.Index(qs, "Item 4"), strings.Index(qs, "Item 3"), strings.Index(qs, "Item 2")
	if !(i4 >= 0 && i4 < i3 && i3 < i2) || strings.Contains(qs, "Item 1") {
		t.Errorf("R6: queued steps not in run order:\n%s", qs)
	}
	line := func(s, title string) string {
		for _, l := range strings.Split(s, "\n") {
			if strings.Contains(l, title) {
				return strings.ToLower(l)
			}
		}
		return ""
	}
	if !strings.Contains(line(qs, "Item 4"), "next") || !strings.Contains(line(qs, "Item 3"), "high") || !strings.Contains(line(qs, "Item 2"), "normal") {
		t.Errorf("R6: priorities or the next mark missing:\n%s", qs)
	}
	if w := text[wait:]; !strings.Contains(w, "Add W") || !strings.Contains(w, "#3") || !strings.Contains(strings.ToLower(w), "low") {
		t.Errorf("R6: waiting section: %s", w)
	}
	if strings.Contains(strings.ToLower(text), "paused") {
		t.Errorf("R6: not paused, but the answer says so:\n%s", text)
	}
}

func TestQueueAnswerEmptyAndOwnerOnly(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	e.start()
	e.c.NewRequest("C1", "U1", "300.1", "queue")
	a := e.waitPost("queue answer", inThread("300.1", "Queue"))
	if n := strings.Count(a.Text, "none"); n < 3 {
		t.Errorf("R6: empty sections should say none (found %d):\n%s", n, a.Text)
	}
	e.c.NewRequest("C1", "U2", "301.1", "queue")
	e.quiet("non-owner", 0)
	if e.count(inThread("301.1", "")) != 0 || strings.Contains(e.ghLogText(), "issue create") {
		t.Errorf("R6: a non-owner got an answer or opened a request:\n%s", e.dump())
	}
}

// --- new requests, plans and splits (R11, R12) ---

func TestPriorityLineInNewRequest(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export\nPriority: HIGH")
	e.waitPost("opened", inThread("100.1", "Opened <"))
	if l := e.levelOf(e.waitReq("100.1")); l != "high" {
		t.Errorf("R11: level = %q, want high", l)
	}
	e.c.NewRequest("C1", "U1", "200.1", "Add an import\nPriority: urgent")
	e.waitPost("opened", inThread("200.1", "Opened <"))
	if l := e.levelOf(e.waitReq("200.1")); l != "" {
		t.Errorf("R11: an unreadable value is ignored in a request: level %q", l)
	}
}

func TestPlanPriorityFlow(t *testing.T) {
	e := newFlow(t, nil, quietRun)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Plan: Three things\nPriority: high\n\nPart 1: First\nDo the first thing.\n\n"+
		"Part 2: Second\nPriority: low\nDo the second thing.\n\nPart 3: Third\nDo the third thing.")
	e.waitPost("plan gate", inThread("100.1", "Open these 3 requests?"))
	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("closed", inThread("100.1", "Split into 3 requests"))
	want := []string{"high", "low", "high"}
	for i, w := range want {
		ts := e.topTS(i)
		e.waitPost("opened", inThread(ts, "Opened <"))
		if l := e.levelOf(e.waitReq(ts)); l != w {
			t.Errorf("R11/R12: part %d level = %q, want %q", i+1, l, w)
		}
	}
}

func TestSplitKeepsOriginPriority(t *testing.T) {
	e := newFlow(t, nil, splitRun(t, questions))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view\nPriority: high")
	e.waitPost("proposal", inThread("100.1", "Split into 2 requests?"))
	var sp splitPlan
	b, err := os.ReadFile(e.c.splitFile(e.c.lookup("C1", "100.1")))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &sp); err != nil || sp.Priority != "high" {
		t.Errorf("R12: split.json priority = %q (%v): %s", sp.Priority, err, b)
	}
	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("closed", inThread("100.1", "Split into 2 requests, each in its own thread"))
	for i := 0; i < 2; i++ {
		ts := e.topTS(i)
		e.waitPost("opened", inThread(ts, "Opened <"))
		if l := e.levelOf(e.waitReq(ts)); l != "high" {
			t.Errorf("R12: part %d level = %q, want high", i+1, l)
		}
	}
}

// A priority reply while a split proposal waits changes what the parts get (R12).
func TestSplitFollowsPriorityReply(t *testing.T) {
	e := newFlow(t, nil, splitRun(t, questions))
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Graded cards in intake, and a Singles All view")
	e.waitPost("proposal", inThread("100.1", "Split into 2 requests?"))
	e.c.Reply("C1", "100.1", "U1", "100.2", "low priority")
	e.waitPost("confirmed", inThread("100.1", "low"))
	e.c.Action(actApproveSplit, "o/app1#7", "U1", "C1", "100.1")
	e.waitPost("closed", inThread("100.1", "Split into 2 requests, each in its own thread")) // approving runs in the background
	ts := e.topTS(0)
	e.waitPost("opened", inThread(ts, "Opened <"))
	if l := e.levelOf(e.waitReq(ts)); l != "low" {
		t.Errorf("R12: level = %q, want low", l)
	}
}

// --- docs ---

func TestRunningDocsCoverPriority(t *testing.T) {
	b, err := os.ReadFile("../../docs/running.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`queue`", "`next`", "high priority", "Priority:"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docs/running.md doesn't mention %s", want)
		}
	}
}
