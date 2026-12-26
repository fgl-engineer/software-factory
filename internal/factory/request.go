package factory

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
)

// Request is one Slack thread / GitHub issue moving through the stages.
type Request struct {
	App      *config.App
	Issue    int
	IssueURL string
	Title    string
	Channel  string
	ThreadTS string
	Stage    string
	Slug     string
	Date     string   // YYYY-MM-DD, names docs/changes/<date>-<slug>/
	PRs      []string // opened PR URLs
	Notes    []string // Phil's messages that arrived while a step was running
	Tests    []TestCommand
	Text     string // Phil's original request
	Priority string // high, low, or "" for normal (priority.go; guarded by Coordinator.mu)

	taken         []string // notes the current job's prompts used; put back if the run hits the usage limit
	limitNotified bool     // the thread was told about the current usage-limit pause
	pending       int      // jobs queued, held or running for this request (guarded by Coordinator.mu)
	running       bool     // one of them is running now
	splitting     bool     // an approved split is opening its threads (guarded by Coordinator.mu)
	next          int64    // its `next` mark, 0 for none; higher is more recent (priority.go; guarded by Coordinator.mu)

	wait *waitState // what it waits for before its next step; nil when it isn't waiting (guarded by Coordinator.mu)

	merged map[string]bool // repos whose PR has merged, as of the current revise (job loop only)
}

type TestCommand struct {
	Repo    string `json:"repo"`
	Command string `json:"command"`
}

func (r *Request) Key() string { return fmt.Sprintf("%s#%d", r.App.IssueRepo, r.Issue) }

func (r *Request) Branch() string { return fmt.Sprintf("factory/%d-%s", r.Issue, r.Slug) }

// ChangesDir is relative to the first repo.
func (r *Request) ChangesDir() string { return fmt.Sprintf("docs/changes/%s-%s", r.Date, r.Slug) }

func (r *Request) takeNotes() string {
	if len(r.Notes) == 0 {
		return ""
	}
	n := "\n\nPhil added these notes while you were working; take them into account:\n- " + strings.Join(r.Notes, "\n- ")
	r.taken = append(r.taken, r.Notes...)
	r.Notes = nil
	return n
}

var marker = regexp.MustCompile(`<!-- factory: channel=(\S+) thread=(\S+) slug=(\S+) date=(\S+) -->`)

// Marker is stored in the issue body so a restart can find the Slack thread again.
func Marker(channel, thread, slug, date string) string {
	return fmt.Sprintf("<!-- factory: channel=%s thread=%s slug=%s date=%s -->", channel, thread, slug, date)
}

// ParseMarker returns channel, thread, slug, date from an issue body.
func ParseMarker(body string) (channel, thread, slug, date string, ok bool) {
	m := marker.FindStringSubmatch(body)
	if m == nil {
		return "", "", "", "", false
	}
	return m[1], m[2], m[3], m[4], true
}

// footer is what NewRequest puts after Phil's text in the issue body.
const footer = "\n---\nRequested by Phil in Slack:"

// RequestText is Phil's original request from an issue body: the text before the factory's
// footer (the last one, so a --- line in his own text is kept).
func RequestText(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if i := strings.LastIndex(body, footer); i >= 0 {
		return strings.TrimSpace(body[:i])
	}
	return strings.TrimSpace(marker.ReplaceAllString(body, ""))
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify makes a short branch- and folder-safe name.
func Slugify(s string) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		s = "request"
	}
	return s
}

var slackLink = regexp.MustCompile(`<([^>|]+)\|([^>]+)>|<([^>|]+)>`)

// Plain turns Slack markup (<url|label>, <url>) into plain text.
func Plain(s string) string {
	return slackLink.ReplaceAllStringFunc(s, func(m string) string {
		p := slackLink.FindStringSubmatch(m)
		if p[2] != "" {
			return p[2]
		}
		return p[3]
	})
}

// Title is the first line of a request, shortened, without Slack markup.
func Title(text string) string {
	t := strings.TrimSpace(strings.SplitN(strings.TrimSpace(Plain(text)), "\n", 2)[0])
	if len(t) > 80 {
		t = strings.TrimSpace(t[:77]) + "..."
	}
	if t == "" {
		t = "Request"
	}
	return t
}

func today() string { return time.Now().Format("2006-01-02") }
