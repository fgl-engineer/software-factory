package factory

import (
	"context"
	"fmt"
	"log"
	"math"
	"time"

	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// LimitError is a role run that failed on the Claude usage limit. The coordinator pauses on it
// instead of blocking the request.
type LimitError struct {
	Role, Step string
	Resume     time.Time
	Err        error
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s (%s): Claude usage limit reached, resume at %s: %v", roleDisplay[e.Role], e.Step, e.Resume.Format(time.RFC3339), e.Err)
}

func (e *LimitError) Unwrap() error { return e.Err }

// paused returns the resume time while the factory is paused for the usage limit. The pause
// lasts until the resume timer fires (the loop clears it then).
func (c *Coordinator) paused() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pausedUntil, !c.pausedUntil.IsZero()
}

// waiting reports whether the factory is paused with a job for r held.
func (c *Coordinator) waiting(r *Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pausedUntil.IsZero() {
		return false
	}
	_, ok := c.queuedFor(r)
	return ok
}

// pause starts (or extends) the usage-limit pause after j's run hit the limit. j goes back into the
// queue with its id, so it runs first within its level when the factory resumes, but after a `next`
// or a higher level. A `next` mark it used is put back: the step didn't finish.
func (c *Coordinator) pause(ctx context.Context, j job, le *LimitError) {
	r := j.req
	j.afterLimit = true
	c.mu.Lock()
	c.pausedUntil = le.Resume
	c.pauseSeq++
	if j.usedNext != 0 && r.next == 0 {
		r.next = j.usedNext
	}
	j.usedNext, j.rerun = 0, false
	c.queue = append(c.queue, j)
	if c.current == j.id {
		c.current = 0 // held, not running: a restart doesn't run it ahead of the queue
	}
	n := len(c.queue)
	r.Notes = append(r.taken, r.Notes...)
	r.taken = nil
	again := r.limitNotified
	r.limitNotified = true
	c.mu.Unlock()
	c.persist()
	c.event(r, runlog.ActorFactory, "usage-limit")
	when := c.resumesAt(le.Resume)
	if again {
		c.logPost(ctx, fmt.Sprintf("Still at the Claude usage limit (%s). Resumes at %s.", r.Key(), when))
		return
	}
	c.say(ctx, r, "", fmt.Sprintf(":hourglass_flowing_sand: The Claude usage limit was reached. The %s (%s) step is waiting; "+
		"the factory resumes at %s. Nothing to do: it carries on by itself.", roleDisplay[le.Role], le.Step, when))
	c.logPost(ctx, fmt.Sprintf("Paused: Claude usage limit reached on %s (%s, %s). Resumes at %s. %s waiting.",
		r.Key(), roleDisplay[le.Role], le.Step, when, plural(n, "job")))
}

// drain ends the pause; the loop then runs the queued jobs in their order (priority.go), pausing
// again if one hits the limit.
func (c *Coordinator) drain(ctx context.Context) {
	c.mu.Lock()
	c.pausedUntil = time.Time{}
	n := len(c.queue)
	c.mu.Unlock()
	c.persist()
	c.logPost(ctx, fmt.Sprintf("Resumed after the Claude usage limit. %s waiting.", plural(n, "job")))
	c.signal()
}

// resumesAt is "15:04 MST (in about 2 h 1 min)" for messages.
func (c *Coordinator) resumesAt(t time.Time) string {
	return fmt.Sprintf("%s (in about %s)", resumeClock(t, c.now()), about(t.Sub(c.now())))
}

// pauseNote is added to a confirmation while paused: who starts when the factory resumes.
func (c *Coordinator) pauseNote(who string) string {
	until, ok := c.paused()
	if !ok {
		return ""
	}
	return fmt.Sprintf(" The factory is paused for the Claude usage limit; the %s starts when it resumes at %s.", who, c.resumesAt(until))
}

// resumeClock shows t in its own zone, with the date when it isn't today there.
func resumeClock(t, now time.Time) string {
	if n := now.In(t.Location()); n.Year() != t.Year() || n.YearDay() != t.YearDay() {
		return t.Format("Mon Jan 2 15:04 MST")
	}
	return t.Format("15:04 MST")
}

// about is a duration rounded up to whole minutes: "45 min", "2 h", "2 h 1 min".
func about(d time.Duration) string {
	mins := int(math.Ceil(d.Minutes()))
	if mins < 1 {
		mins = 1
	}
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	if mins%60 == 0 {
		return fmt.Sprintf("%d h", mins/60)
	}
	return fmt.Sprintf("%d h %d min", mins/60, mins%60)
}

func plural(n int, what string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", what)
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func (c *Coordinator) logPost(ctx context.Context, text string) {
	if _, err := c.slack.Post(ctx, slackbot.Message{Channel: c.cfg.LogChannel.ID, Text: text}); err != nil {
		log.Printf("slack post: %v", err)
	}
}
