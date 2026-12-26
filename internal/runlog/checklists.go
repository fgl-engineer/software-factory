package runlog

import (
	"database/sql"
	"errors"
	"time"
)

// A checklist is how to check a request once it's live: the steps the business analyst wrote with
// the final check, and where the person got to with them. The steps are stored as JSON; the factory
// package owns their shape.
const checklistSchema = `
CREATE TABLE IF NOT EXISTS checklists (
  issue_repo TEXT NOT NULL,
  issue INTEGER NOT NULL,
  channel TEXT NOT NULL DEFAULT '',
  thread_ts TEXT NOT NULL DEFAULT '',
  steps TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT '',
  followup TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (issue_repo, issue)
);
CREATE INDEX IF NOT EXISTS checklists_thread ON checklists(channel, thread_ts);
`

// Where a checklist stands.
const (
	CheckNone    = ""        // not merged yet, or merged before checklists existed
	CheckPending = "pending" // merged, waiting for the person to check it
	CheckWorks   = "works"   // checked: it works
	CheckWrong   = "wrong"   // checked: something's wrong; waiting to hear what
	CheckFixing  = "fixing"  // a follow-up request was opened for what's wrong
	// CheckNotNeeded: merged, and none of its steps needs the owner's eyes (only host work or what
	// tests prove). It never waits and is never marked as checked.
	CheckNotNeeded = "not_needed"
)

// Checklist is one request's checklist.
type Checklist struct {
	IssueRepo string
	Issue     int
	Channel   string
	ThreadTS  string
	Steps     string // JSON; "" when none were written
	State     string
	Followup  string // the fix's issue URL, once state is CheckFixing
}

// SetSteps saves a request's steps, replacing earlier ones. Its state is kept.
func (l *Log) SetSteps(issueRepo string, issue int, steps string) error {
	_, err := l.db.Exec(`INSERT INTO checklists (issue_repo, issue, steps, updated_at) VALUES (?,?,?,?)
		ON CONFLICT (issue_repo, issue) DO UPDATE SET steps=excluded.steps, updated_at=excluded.updated_at`,
		issueRepo, issue, steps, ts(time.Now()))
	return err
}

// AskCheck records a merged request's thread, so its buttons and replies still work after a restart
// (a merged request isn't loaded again), and puts it in state: CheckPending to wait for a check, or
// CheckNotNeeded. A checklist that already has a state keeps it.
func (l *Log) AskCheck(issueRepo string, issue int, channel, threadTS, state string) error {
	_, err := l.db.Exec(`INSERT INTO checklists (issue_repo, issue, channel, thread_ts, state, updated_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT (issue_repo, issue) DO UPDATE SET channel=excluded.channel, thread_ts=excluded.thread_ts,
		state=CASE WHEN state='' THEN excluded.state ELSE state END, updated_at=excluded.updated_at`,
		issueRepo, issue, channel, threadTS, state, ts(time.Now()))
	return err
}

const checklistCols = `issue_repo, issue, channel, thread_ts, steps, state, followup`

func (l *Log) checklist(where string, args ...any) (Checklist, bool, error) {
	var k Checklist
	err := l.db.QueryRow(`SELECT `+checklistCols+` FROM checklists WHERE `+where, args...).
		Scan(&k.IssueRepo, &k.Issue, &k.Channel, &k.ThreadTS, &k.Steps, &k.State, &k.Followup)
	if errors.Is(err, sql.ErrNoRows) {
		return k, false, nil
	}
	return k, err == nil, err
}

// Checklist returns a request's checklist, if it has one.
func (l *Log) Checklist(issueRepo string, issue int) (Checklist, bool, error) {
	return l.checklist(`issue_repo=? AND issue=?`, issueRepo, issue)
}

// ChecklistByThread returns the checklist of the merged request in a Slack thread, if any.
func (l *Log) ChecklistByThread(channel, threadTS string) (Checklist, bool, error) {
	return l.checklist(`channel=? AND thread_ts=? AND state<>'' ORDER BY updated_at DESC LIMIT 1`, channel, threadTS)
}

// MoveCheck changes a checklist from state from to state to. False: it was no longer in from (a
// second click, say), and nothing changed.
func (l *Log) MoveCheck(issueRepo string, issue int, from, to string) (bool, error) {
	res, err := l.db.Exec(`UPDATE checklists SET state=?, updated_at=? WHERE issue_repo=? AND issue=? AND state=?`,
		to, ts(time.Now()), issueRepo, issue, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetFollowup records the request opened to fix what was wrong.
func (l *Log) SetFollowup(issueRepo string, issue int, url string) error {
	_, err := l.db.Exec(`UPDATE checklists SET followup=? WHERE issue_repo=? AND issue=?`, url, issueRepo, issue)
	return err
}

// Unchecked lists the merged requests still waiting to be checked, or waiting to hear what's wrong,
// newest first.
func (l *Log) Unchecked() ([]MergedRequest, error) {
	return l.merged(`k.state IN ('pending','wrong')`)
}
