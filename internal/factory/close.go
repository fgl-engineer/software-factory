package factory

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strings"

	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/runlog"
)

// closeCommand matches a thread reply that closes the request: `close` or `cancel`, with any
// trailing punctuation (the text is lower-cased and trimmed first).
var closeCommand = regexp.MustCompile(`^(close|cancel)[.!?,;:]*$`)

func isCloseCommand(text string) bool {
	return closeCommand.MatchString(strings.ToLower(strings.TrimSpace(text)))
}

// errClosed ends a step whose request was closed: invoke returns it instead of running (or using)
// a role turn, and do drops it quietly.
var errClosed = errors.New("request closed")

// closeHow is who closed a request.
type closeHow int

const (
	closeByOwner closeHow = iota // `close` / `cancel` in its thread
	closeByIssue                 // its issue was closed on GitHub
)

// markClosed makes r done in memory, before anything else, so no job runs for it from here on: it
// drops r's queued jobs, its `next` mark and saved notes. It reports whether a step for r is running, and false in ok
// when r was already done.
func (c *Coordinator) markClosed(r *Request) (running, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Stage == "done" {
		return false, false
	}
	r.Stage = "done"
	r.Notes, r.taken, r.wait, r.next = nil, nil, nil, 0
	kept := c.queue[:0]
	for _, j := range c.queue {
		if j.req == r {
			if r.pending--; r.pending < 0 {
				r.pending = 0
			}
			continue
		}
		kept = append(kept, j)
	}
	c.queue = kept
	out := c.outstanding[:0]
	for _, j := range c.outstanding {
		if j.req != r || j.id == c.current {
			out = append(out, j)
		}
	}
	c.outstanding = out
	return r.running, true
}

// finishClose records a close that markClosed made: the stage label, the ledger outcome, the
// owner's close event, the issue (closed with a comment unless it's closed already) and one post
// in the thread. PRs are only read, never changed.
func (c *Coordinator) finishClose(ctx context.Context, r *Request, how closeHow, running bool) {
	c.persist() // its held jobs and notes are gone (markClosed)
	c.event(r, runlog.ActorOwner, "close")
	c.event(r, runlog.ActorFactory, "stage:done")
	if err := gh.SetStage(ctx, r.App.IssueRepo, r.Issue, "done"); err != nil {
		log.Printf("set stage done on %s: %v", r.Key(), err)
	}
	if err := c.log.Outcome(r.App.IssueRepo, r.Issue, runlog.OutcomeClosed); err != nil {
		log.Printf("runlog: %v", err)
	}
	var st prStatus
	if len(r.PRs) > 0 {
		st = c.prStatuses(ctx, r)
	}
	if how == closeByOwner {
		if err := gh.Close(ctx, r.App.IssueRepo, r.Issue, "Closed by Phil from the Slack thread, without merging."); err != nil {
			log.Printf("closing %s: %v", r.Key(), err)
		}
	}
	c.say(ctx, r, "", closeMessage(how, st, running))
	log.Printf("%s closed (%s)", r.Key(), map[closeHow]string{closeByOwner: "by its owner", closeByIssue: "issue closed"}[how])
	c.cleanFinished(r)
}

// closeMessage is the thread's confirmation of a close.
func closeMessage(how closeHow, st prStatus, running bool) string {
	s := ":no_entry_sign: Closed without merging. No further steps will run for it."
	if how == closeByIssue {
		s = ":no_entry_sign: The issue was closed on GitHub, so I've closed this request without merging. No further steps will run for it."
	}
	if running && how == closeByOwner {
		s += " The step that was running finishes on its own, and its result is dropped."
	}
	if len(st.open) > 0 {
		s += " Still open, close them yourself if you don't want them: " + strings.Join(st.open, ", ") + "."
	}
	if len(st.merged) > 0 {
		s += " Already merged: " + strings.Join(st.merged, ", ") + ". It's recorded as closed, not merged."
	}
	return s
}

// pollClosedIssues closes the requests whose issue was closed on GitHub by hand. It lists each
// app's open factory issues once, and closes a request missing from that list only once a view of
// its issue says CLOSED: any error leaves the request alone until the next poll.
func (c *Coordinator) pollClosedIssues(ctx context.Context) {
	c.mu.Lock()
	byRepo := map[string][]*Request{}
	var repos []string
	for _, r := range c.reqs {
		if r.Stage == "done" || r.Issue == 0 {
			continue
		}
		if _, ok := byRepo[r.App.IssueRepo]; !ok {
			repos = append(repos, r.App.IssueRepo)
		}
		byRepo[r.App.IssueRepo] = append(byRepo[r.App.IssueRepo], r)
	}
	c.mu.Unlock()
	for _, repo := range repos {
		open, err := gh.OpenIssueNumbers(ctx, repo)
		if err != nil {
			log.Printf("listing open issues in %s: %v", repo, err)
			continue
		}
		listed := map[int]bool{}
		for _, n := range open {
			listed[n] = true
		}
		for _, r := range byRepo[repo] {
			if listed[r.Issue] {
				continue
			}
			is, err := gh.GetIssue(ctx, repo, r.Issue)
			if err != nil || !strings.EqualFold(is.State, "CLOSED") {
				if err != nil {
					log.Printf("reading %s: %v", r.Key(), err)
				}
				continue
			}
			if running, ok := c.markClosed(r); ok {
				c.finishClose(ctx, r, closeByIssue, running)
			}
		}
	}
}
