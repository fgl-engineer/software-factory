package factory

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Choosing what runs next. Every request has a level, high, normal (the default) or low, and request
// jobs run high before normal before low, in the order they were queued within a level. Phil can
// also reply `next` in a request's thread: its next step then runs before everything else queued
// (the most recent `next` first), once. The level and the `next` mark live on the request, so every
// step of it uses them, and they're saved with the queue (persist.go).
//
// Request jobs wait in one list, c.queue, paused or not; ordered() is the only place the run order
// is decided, so the loop and the `queue` answer always agree. A running step is never interrupted.

const (
	prioHigh   = "high"
	prioNormal = "normal"
	prioLow    = "low"
)

var (
	nextCommand     = regexp.MustCompile(`^next[.!?,;:]*$`)
	priorityCommand = regexp.MustCompile(`^(high|normal|low)\s+priority[.!?,;:]*$`)
	queueCommand    = regexp.MustCompile(`^queue[.!?]*$`)
	priorityLineRE  = regexp.MustCompile(`(?i)^[\s*_]*priority[\s*_]*:[\s*_]*(.+?)[\s*_.]*$`)
)

// parseLevel reads high, normal or low (any case, trailing dots dropped). Normal is "".
func parseLevel(s string) (string, bool) {
	switch strings.ToLower(strings.TrimRight(strings.TrimSpace(s), ".")) {
	case prioHigh:
		return prioHigh, true
	case prioNormal:
		return "", true
	case prioLow:
		return prioLow, true
	}
	return "", false
}

// levelName is the level as shown: "" is normal.
func levelName(p string) string {
	if p == "" {
		return prioNormal
	}
	return p
}

func levelRank(p string) int {
	switch p {
	case prioHigh:
		return 0
	case prioLow:
		return 2
	}
	return 1
}

func isNextCommand(text string) bool {
	return nextCommand.MatchString(strings.ToLower(strings.TrimSpace(text)))
}

// priorityReply returns the level a whole-message `<level> priority` reply sets.
func priorityReply(text string) (string, bool) {
	m := priorityCommand.FindStringSubmatch(strings.ToLower(strings.TrimSpace(text)))
	if m == nil {
		return "", false
	}
	return parseLevel(m[1])
}

func isQueueCommand(text string) bool {
	return queueCommand.MatchString(strings.ToLower(strings.TrimSpace(text)))
}

// priorityLine reads the level from a new request's first readable "Priority: high" line; unreadable
// values are ignored.
func priorityLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if m := priorityLineRE.FindStringSubmatch(l); m != nil {
			if p, ok := parseLevel(m[1]); ok {
				return p
			}
		}
	}
	return ""
}

// jobKindName is a job's kind as shown in the `queue` answer.
func jobKindName(kind string) string {
	switch kind {
	case "ba":
		return "business analyst"
	case "resume":
		return "resume build"
	}
	return kind
}

// markOf is the `next` mark j carries: its request's, when j is that request's earliest queued job.
// Callers hold c.mu.
func markOf(j job, first map[*Request]int64) int64 {
	if j.req == nil || first[j.req] != j.id {
		return 0
	}
	return j.req.next
}

// ordered returns the queued request jobs in the order they run: a step cut off by a restart first,
// then `next` marks (most recent first), then the level, then the order they were queued. Callers
// hold c.mu.
func (c *Coordinator) ordered() []job {
	out := slices.Clone(c.queue)
	first := c.firstJobs()
	slices.SortStableFunc(out, func(a, b job) int {
		if a.rerun != b.rerun {
			if a.rerun {
				return -1
			}
			return 1
		}
		if ma, mb := markOf(a, first), markOf(b, first); ma != mb {
			if ma > mb {
				return -1
			}
			return 1
		}
		if ra, rb := levelRank(a.req.Priority), levelRank(b.req.Priority); ra != rb {
			return ra - rb
		}
		switch {
		case a.id < b.id:
			return -1
		case a.id > b.id:
			return 1
		}
		return 0
	})
	return out
}

// firstJobs is each request's earliest queued job id. Callers hold c.mu.
func (c *Coordinator) firstJobs() map[*Request]int64 {
	first := map[*Request]int64{}
	for _, j := range c.queue {
		if f, ok := first[j.req]; !ok || j.id < f {
			first[j.req] = j.id
		}
	}
	return first
}

// pick takes the job to run next off the queue; false while paused or when nothing is queued. A
// `next` mark it carries is used up.
func (c *Coordinator) pick() (job, bool) {
	c.mu.Lock()
	if !c.pausedUntil.IsZero() || len(c.queue) == 0 {
		c.mu.Unlock()
		return job{}, false
	}
	first := c.firstJobs()
	j := c.ordered()[0]
	if m := markOf(j, first); m != 0 {
		j.usedNext = m
		j.req.next = 0
	}
	for i, q := range c.queue {
		if q.id == j.id {
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			break
		}
	}
	c.mu.Unlock()
	if j.usedNext != 0 {
		c.persist()
	}
	return j, true
}

// signal wakes the loop to pick a job (never blocks).
func (c *Coordinator) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// queuedFor returns r's earliest queued job, if it has one. Callers hold c.mu.
func (c *Coordinator) queuedFor(r *Request) (job, bool) {
	var best job
	found := false
	for _, j := range c.queue {
		if j.req == r && (!found || j.id < best.id) {
			best, found = j, true
		}
	}
	return best, found
}

// setNext handles a `next` reply: r's next step runs before everything else queued.
func (c *Coordinator) setNext(ctx context.Context, r *Request, ts string) {
	c.mu.Lock()
	c.nextSeq++
	r.next = c.nextSeq
	j, queued := c.queuedFor(r)
	w := r.wait
	until := c.pausedUntil
	c.mu.Unlock()
	c.persist()
	log.Printf("%s: next", r.Key())
	c.slack.React(ctx, r.Channel, ts, "eyes")
	switch {
	case queued:
		msg := fmt.Sprintf(":arrow_up: Moved up: this request's next step (%s) runs before everything else queued, once the current step finishes.", jobKindName(j.kind))
		if !until.IsZero() {
			msg = fmt.Sprintf(":arrow_up: Moved up: this request's next step (%s) runs first when the factory resumes after the Claude usage limit, at %s.",
				jobKindName(j.kind), c.resumesAt(until))
		}
		c.say(ctx, r, "", msg)
	case w != nil:
		c.say(ctx, r, "", "This waits for "+c.depNames(c.unmerged(w.After))+", so nothing starts yet. Your `next` is kept: its first step runs "+
			"ahead of the queue once that has merged. Do you want those moved up too? Reply `next` in their threads.")
	default:
		c.say(ctx, r, "", "Noted. No step is queued for this request right now, so `next` applies to the next one it queues.")
	}
}

// setPriority handles a `<level> priority` reply.
func (c *Coordinator) setPriority(ctx context.Context, r *Request, ts, level string) {
	c.mu.Lock()
	same := r.Priority == level
	r.Priority = level
	approval := r.Stage == "approval"
	c.mu.Unlock()
	c.persist()
	if approval && c.hasSplit(r) {
		if p, err := c.readSplit(r); err == nil {
			p.Priority = level
			if err := c.writeSplit(r, p); err != nil {
				log.Printf("%s: saving the split: %v", r.Key(), err)
			}
		}
	}
	log.Printf("%s: priority %s", r.Key(), levelName(level))
	c.slack.React(ctx, r.Channel, ts, "eyes")
	if same {
		c.say(ctx, r, "", fmt.Sprintf("Already %s priority.", levelName(level)))
		return
	}
	var what string
	switch level {
	case prioHigh:
		what = ":arrow_up: Priority: *high*. Its queued and later steps run before normal and low ones."
	case prioLow:
		what = ":arrow_down: Priority: *low*. Its queued and later steps run after high and normal ones."
	default:
		what = "Priority: *normal*. Its queued and later steps run after high ones and before low ones, in the order they were queued."
	}
	c.say(ctx, r, "", what)
}

// --- the `queue` answer ---

type queueLine struct {
	req   *Request
	kind  string
	level string
	next  bool
}

type waitLine struct {
	req   *Request
	level string
	after []string
	next  bool
}

// queueSnap is what the `queue` answer shows, with names and links already filled in.
type queueSnap struct {
	running     string // "" when nothing runs
	queued      []string
	waiting     []string
	pausedUntil time.Time
	resumes     string
}

func queueText(s queueSnap) string {
	var b strings.Builder
	b.WriteString("*Queue*\n")
	run := s.running
	if run == "" {
		run = "none"
	}
	fmt.Fprintf(&b, "*Running now:* %s\n", run)
	b.WriteString("*Queued*, in the order they run")
	if !s.pausedUntil.IsZero() {
		fmt.Fprintf(&b, " (paused for the Claude usage limit; resumes at %s)", s.resumes)
	}
	b.WriteString(":\n")
	if len(s.queued) == 0 {
		b.WriteString("none\n")
	}
	for i, q := range s.queued {
		fmt.Fprintf(&b, "%d. %s\n", i+1, q)
	}
	b.WriteString("*Waiting for other requests:*\n")
	if len(s.waiting) == 0 {
		b.WriteString("none\n")
	}
	for _, w := range s.waiting {
		fmt.Fprintf(&b, "• %s\n", w)
	}
	return strings.TrimRight(b.String(), "\n")
}

// reqLink is a request for a post: its thread, linked, with its key and title.
func (c *Coordinator) reqLink(ctx context.Context, r *Request) string {
	label := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "/").Replace(fmt.Sprintf("%s %s", r.Key(), r.Title))
	if link := c.slack.Permalink(ctx, r.Channel, r.ThreadTS); link != "" {
		return fmt.Sprintf("<%s|%s>", link, label)
	}
	return label
}

// postQueue answers a `queue` mention: the step running, the queued ones in run order, and the
// requests waiting for others.
func (c *Coordinator) postQueue(channel, ts string) {
	ctx := c.ctx
	c.slack.React(ctx, channel, ts, "eyes")
	c.mu.Lock()
	var running *job
	if c.current != 0 {
		for _, j := range c.outstanding {
			if j.id == c.current && j.req != nil {
				j := j
				running = &j
				break
			}
		}
	}
	first := c.firstJobs()
	var queued []queueLine
	for _, j := range c.ordered() {
		queued = append(queued, queueLine{req: j.req, kind: j.kind, level: j.req.Priority, next: markOf(j, first) != 0})
	}
	var waiting []waitLine
	for _, r := range c.reqs {
		if r.wait != nil && r.Stage != "done" {
			waiting = append(waiting, waitLine{req: r, level: r.Priority, after: r.wait.After, next: r.next != 0})
		}
	}
	until := c.pausedUntil
	c.mu.Unlock()
	slices.SortFunc(waiting, func(a, b waitLine) int { return strings.Compare(a.req.Key(), b.req.Key()) })

	s := queueSnap{pausedUntil: until}
	if !until.IsZero() {
		s.resumes = c.resumesAt(until)
	}
	if running != nil {
		s.running = fmt.Sprintf("%s: %s", c.reqLink(ctx, running.req), jobKindName(running.kind))
	}
	for _, q := range queued {
		line := fmt.Sprintf("%s: %s, %s", c.reqLink(ctx, q.req), jobKindName(q.kind), levelName(q.level))
		if q.next {
			line += ", :arrow_up: next"
		}
		s.queued = append(s.queued, line)
	}
	for _, w := range waiting {
		line := fmt.Sprintf("%s, %s: waits for %s", c.reqLink(ctx, w.req), levelName(w.level), c.depNames(c.unmerged(w.after)))
		if w.next {
			line += " (`next` kept for when it starts)"
		}
		s.waiting = append(s.waiting, line)
	}
	if _, err := c.slack.Post(ctx, slackbot.Message{Channel: channel, ThreadTS: ts, Text: queueText(s)}); err != nil {
		log.Printf("queue answer: %v", err)
	}
}
