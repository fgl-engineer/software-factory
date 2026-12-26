package factory

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Restarts keep the queue. Every request job from enqueue until it finishes, the usage-limit pause
// and Phil's notes waiting for a step are saved to <data_dir>/state/queue.json, and restored on
// start. A restart (a deploy, a crash) then picks up where the factory was: queued and held jobs
// run in their order, a pause holds until its resume time, and a job that was running is run
// again. Before this, a restart dropped them all and left building requests blocked.

type savedJob struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Key        string `json:"key"` // owner/repo#n
	Text       string `json:"text,omitempty"`
	AfterLimit bool   `json:"after_limit,omitempty"`
	Running    bool   `json:"running,omitempty"`
}

type savedState struct {
	PausedUntil time.Time           `json:"paused_until,omitzero"`
	Jobs        []savedJob          `json:"jobs"`
	Notes       map[string][]string `json:"notes,omitempty"`

	Waits map[string]*waitState `json:"waits,omitempty"` // requests waiting for others (waits.go)

	// Requests' levels and `next` marks (priority.go), for requests that have either. A file without
	// it loads as normal, no marks.
	Requests map[string]savedRequest `json:"requests,omitempty"`
}

// savedRequest is a request's place in the order: its level ("" normal) and its `next` mark.
type savedRequest struct {
	Priority string `json:"priority,omitempty"`
	Next     int64  `json:"next,omitempty"`
}

var stateFileMu sync.Mutex

func (c *Coordinator) stateFile() string { return filepath.Join(c.cfg.DataDir, "state", "queue.json") }

// persist saves the current queue. Callers must not hold c.mu.
func (c *Coordinator) persist() {
	c.mu.Lock()
	st := savedState{PausedUntil: c.pausedUntil, Notes: map[string][]string{}, Waits: map[string]*waitState{}, Requests: map[string]savedRequest{}}
	for _, j := range c.outstanding {
		st.Jobs = append(st.Jobs, savedJob{ID: j.id, Kind: j.kind, Key: j.req.Key(), Text: j.text, AfterLimit: j.afterLimit,
			Running: j.id == c.current})
	}
	for _, r := range c.reqs {
		if r.wait != nil && r.Stage != "done" {
			st.Waits[r.Key()] = r.wait
		}
		if (r.Priority != "" || r.next != 0) && r.Stage != "done" {
			st.Requests[r.Key()] = savedRequest{Priority: r.Priority, Next: r.next}
		}
		if n := append(append([]string{}, r.taken...), r.Notes...); len(n) > 0 && r.Stage != "done" {
			st.Notes[r.Key()] = n
		}
	}
	c.mu.Unlock()

	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		log.Printf("saving the queue: %v", err)
		return
	}
	stateFileMu.Lock()
	defer stateFileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(c.stateFile()), 0o755); err != nil {
		log.Printf("saving the queue: %v", err)
		return
	}
	tmp := c.stateFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("saving the queue: %v", err)
		return
	}
	if err := os.Rename(tmp, c.stateFile()); err != nil {
		log.Printf("saving the queue: %v", err)
	}
}

// loadState reads the saved queue; a missing or unreadable file is an empty one.
func (c *Coordinator) loadState() savedState {
	var st savedState
	b, err := os.ReadFile(c.stateFile())
	if err != nil {
		return st
	}
	if err := json.Unmarshal(b, &st); err != nil {
		log.Printf("reading the saved queue: %v (starting empty)", err)
		return savedState{}
	}
	return st
}

// savedKeys is the requests with a saved job or wait: recover leaves these as they are.
func (st savedState) savedKeys() map[string]bool {
	keys := map[string]bool{}
	for _, j := range st.Jobs {
		keys[j.Key] = true
	}
	for k := range st.Waits {
		keys[k] = true
	}
	return keys
}

// restore puts the saved queue back after recover: notes, waits, levels and `next` marks onto their
// requests, then the jobs into the queue (they wait there while the pause is still on). Jobs for
// requests that are gone or done are dropped.
func (c *Coordinator) restore(st savedState) {
	c.mu.Lock()
	byKey := map[string]*Request{}
	for _, r := range c.reqs {
		byKey[r.Key()] = r
	}
	for k, n := range st.Notes {
		if r := byKey[k]; r != nil && r.Stage != "done" {
			r.Notes = append(n, r.Notes...)
		}
	}
	for k, w := range st.Waits {
		if r := byKey[k]; r != nil && r.Stage != "done" {
			r.wait = w
		}
	}
	for k, s := range st.Requests {
		if s.Next > c.nextSeq {
			c.nextSeq = s.Next
		}
		if r := byKey[k]; r != nil && r.Stage != "done" {
			if p, ok := parseLevel(s.Priority); ok {
				r.Priority = p
			}
			r.next = s.Next
		}
	}
	paused := !st.PausedUntil.IsZero() && st.PausedUntil.After(c.now())
	if paused {
		c.pausedUntil = st.PausedUntil
		c.pauseSeq++
	}
	var rerun []*Request
	for _, s := range st.Jobs {
		r := byKey[s.Key]
		if r == nil || r.Stage == "done" {
			continue
		}
		if s.ID > c.lastID {
			c.lastID = s.ID
		}
		j := job{id: s.ID, kind: s.Kind, req: r, text: s.Text, afterLimit: s.AfterLimit, rerun: s.Running}
		r.pending++
		c.outstanding = append(c.outstanding, j)
		c.queue = append(c.queue, j)
		if s.Running {
			rerun = append(rerun, r)
		}
	}
	c.mu.Unlock()
	c.signal()
	if n := len(st.Jobs); n > 0 {
		log.Printf("restored %d saved job(s); paused=%t", n, paused)
	}
	for _, r := range rerun {
		c.say(c.ctx, r, "", "The factory restarted during this step. It runs again from where the work stands; nothing to do.")
	}
	c.persist()
}
