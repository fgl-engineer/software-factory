package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/gh"
	"github.com/Phil-Win/software-factory/internal/runlog"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// Checking what shipped. The business analyst writes a few steps with its final check: what to do on
// the live app and what should happen. When the request's PRs merge, the steps go in its thread with
// two buttons. Works puts a check mark on the request's message. Something's wrong asks what, and
// the answer opens a new request for the fix. "what shipped today?" lists what merged with the same
// steps and buttons, and "what needs checking?" lists what nobody has checked yet.
//
// A merged request isn't loaded again after a restart, so everything here works from the run log
// (runlog.Checklist), not from Coordinator.reqs.

// checkStep is one step of a checklist. Owner says who does it (stepOwner, stepAdmin or stepTests); it
// is nil only on steps saved before owners existed, which are shown as they always were.
type checkStep struct {
	Owner   *string `json:"owner,omitempty"`
	Do      string  `json:"do"`
	Expect  string  `json:"expect"`
	Link    string  `json:"link,omitempty"`
	Test    string  `json:"test,omitempty"`    // the test that covers a stepTests step
	Changes string  `json:"changes,omitempty"` // the real data an owner step changes (only when that's the feature)
	Undo    string  `json:"undo,omitempty"`    // how to undo Changes
}

// Who does a step.
const (
	stepOwner = "owner" // the person who asked: a quick look at a page
	stepAdmin = "admin" // host work
	stepTests = "tests" // an automated test proves it
)

const (
	maxSteps      = 12  // steps saved, all owners
	maxOwnerSteps = 3   // steps the owner is asked to do
	maxStepText   = 400 // characters of a step's action or result
	// maxShippedDetail is how many unchecked requests an answer lists with their steps; the rest are
	// titles only.
	maxShippedDetail = 15
)

// liveAddresses tells the business analyst which addresses its steps may link to.
func liveAddresses(app *config.App) string {
	var out []string
	for _, r := range app.Repos {
		if r.LiveURL != "" {
			out = append(out, r.Name+": "+r.LiveURL)
		}
	}
	if len(out) == 0 {
		return "No live addresses are configured: leave every link empty and name the page instead."
	}
	return "Live addresses: " + strings.Join(out, "; ") + ". Link only to pages under these."
}

// liveLink returns link if it's a page under one of the app's live addresses, else "": the analyst
// may misremember an address, and a wrong link is worse than none.
func liveLink(app *config.App, link string) string {
	link = strings.TrimSpace(link)
	u, err := url.Parse(link)
	if err != nil || link == "" || u.User != nil || strings.ContainsAny(link, "<>| \t\r\n") {
		return ""
	}
	for _, r := range app.Repos {
		live, err := url.Parse(r.LiveURL)
		if err != nil || r.LiveURL == "" || u.Scheme != live.Scheme || !strings.EqualFold(u.Host, live.Host) {
			continue
		}
		base := strings.TrimRight(live.Path, "/")
		if u.Path == base || strings.HasPrefix(u.Path, base+"/") {
			return link
		}
	}
	return ""
}

// saveSteps keeps the steps from a passed final check until the request merges. Every step is saved
// with an owner ("" when it gave none), so it's never taken for one saved before owners existed.
func (c *Coordinator) saveSteps(r *Request, steps []checkStep) {
	var out []checkStep
	for _, s := range steps {
		s.Do, s.Expect = oneLine(s.Do, maxStepText), oneLine(s.Expect, maxStepText)
		if s.Do == "" {
			continue
		}
		owner := ""
		if s.Owner != nil {
			owner = strings.ToLower(strings.TrimSpace(*s.Owner))
		}
		s.Owner = &owner
		s.Test, s.Changes, s.Undo = oneLine(s.Test, maxStepText), oneLine(s.Changes, maxStepText), oneLine(s.Undo, maxStepText)
		s.Link = liveLink(r.App, s.Link)
		if out = append(out, s); len(out) == maxSteps {
			break
		}
	}
	text := "" // none: replaces the steps of an earlier version of the change
	if len(out) > 0 {
		b, err := json.Marshal(out)
		if err != nil {
			log.Printf("%s: steps: %v", r.Key(), err)
			return
		}
		text = string(b)
	}
	if err := c.log.SetSteps(r.App.IssueRepo, r.Issue, text); err != nil {
		log.Printf("runlog: %v", err)
	}
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// stepParts renders stored steps, one Slack section each.
func stepParts(stored, issueURL string) []string {
	var steps []checkStep
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &steps); err != nil {
			log.Printf("steps: %v", err)
		}
	}
	if len(steps) == 0 {
		return []string{fmt.Sprintf("No steps were written for this one. Compare it with <%s|the requirements>.", issueURL)}
	}
	var out []string
	for i, s := range steps {
		p := fmt.Sprintf("*%d.* %s", i+1, slackEscape.Replace(s.Do))
		if s.Link != "" {
			p += " (<" + slackEscape.Replace(s.Link) + "|open>)"
		}
		if s.Expect != "" {
			p += "\n_You should see:_ " + slackEscape.Replace(s.Expect)
		}
		out = append(out, p)
	}
	return out
}

// postChecklist posts a request's check with the Works / Something's wrong buttons.
func (c *Coordinator) postChecklist(ctx context.Context, channel, thread string, parts []string, key string) {
	if _, err := c.slack.Post(ctx, slackbot.Message{Channel: channel, ThreadTS: thread, Text: strings.Join(parts, "\n\n"),
		Blocks: slackbot.CheckBlocks(parts, actWorks, actWrong, key)}); err != nil {
		log.Printf("slack post: %v", err)
	}
}

// askCheck asks Phil to check a request that just merged: his steps with the buttons, plus the admin's
// block and what the tests cover. A request with nothing for him isn't waiting for a check: its thread
// says why, with no buttons.
func (c *Coordinator) askCheck(ctx context.Context, r *Request, migrations bool) {
	k, _, err := c.log.Checklist(r.App.IssueRepo, r.Issue)
	if err != nil {
		log.Printf("runlog: %v", err)
	}
	p := planSteps(k.Steps)
	state := runlog.CheckPending
	if p.notNeeded() {
		state = runlog.CheckNotNeeded
	}
	if err := c.log.AskCheck(r.App.IssueRepo, r.Issue, r.Channel, r.ThreadTS, state); err != nil {
		log.Printf("runlog: %v", err)
		return // the buttons couldn't work
	}
	if k, _, err = c.log.Checklist(r.App.IssueRepo, r.Issue); err != nil { // a state set earlier wins
		log.Printf("runlog: %v", err)
	}
	owner, admin := c.ownerNames()
	title := c.log.RequestTitle(r.App.IssueRepo, r.Issue)
	if title == "" {
		title = r.Title
	}
	context := fmt.Sprintf("Request: %s (%s), app: %s", oneLine(title, 80), r.Key(), c.appName(r.App.Key))
	if k.State == runlog.CheckNotNeeded {
		parts := append([]string{":mag: *Nothing for Phil to check*: " + notNeededReason(p, admin) + "."},
			planParts(p, k.Steps, r.IssueURL, owner, admin, context)...)
		c.sayIn(ctx, r.Channel, r.ThreadTS, strings.Join(parts, "\n\n"))
		return
	}
	when := "once it's live"
	if migrations {
		when = "once it's live and the migration is applied"
	}
	parts := append([]string{":mag: *Check it* " + when + ":"}, planParts(p, k.Steps, r.IssueURL, owner, admin, context)...)
	c.postChecklist(ctx, r.Channel, r.ThreadTS, parts, r.Key())
}

// splitKey splits a request key, owner/repo#n.
func splitKey(key string) (repo string, issue int, ok bool) {
	i := strings.LastIndex(key, "#")
	if i < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(key[i+1:])
	return key[:i], n, err == nil && n > 0
}

// checkAction handles a press of Works or Something's wrong. channel and thread are where it was
// pressed: the request's own thread, or a "what shipped" answer.
func (c *Coordinator) checkAction(ctx context.Context, action, key, channel, thread string) {
	repo, issue, ok := splitKey(key)
	if !ok {
		return
	}
	k, ok, err := c.log.Checklist(repo, issue)
	if err != nil || !ok {
		log.Printf("%s: %s pressed, no checklist (%v)", key, action, err)
		return
	}
	if k.State == runlog.CheckNotNeeded { // nothing to check, so never marked as checked
		log.Printf("%s: %s pressed, but it needs no check", key, action)
		return
	}
	if action == actWorks {
		c.markWorks(ctx, k, channel, thread)
	} else {
		c.markWrong(ctx, k, channel, thread)
	}
}

func (c *Coordinator) sayIn(ctx context.Context, channel, thread, text string) {
	if _, err := c.slack.Post(ctx, slackbot.Message{Channel: channel, ThreadTS: thread, Text: text}); err != nil {
		log.Printf("slack post: %v", err)
	}
}

func (c *Coordinator) checkEvent(k runlog.Checklist, kind string) {
	if err := c.log.Event(k.IssueRepo, k.Issue, runlog.ActorOwner, kind); err != nil {
		log.Printf("runlog: %v", err)
	}
}

// moveCheck moves k to state to. False: it's there already, or another click got there first.
func (c *Coordinator) moveCheck(k runlog.Checklist, to string) bool {
	if k.State == to {
		return false
	}
	ok, err := c.log.MoveCheck(k.IssueRepo, k.Issue, k.State, to)
	if err != nil {
		log.Printf("runlog: %v", err)
	}
	return ok
}

func (c *Coordinator) markWorks(ctx context.Context, k runlog.Checklist, channel, thread string) {
	if !c.moveCheck(k, runlog.CheckWorks) {
		return
	}
	c.checkEvent(k, "check_works")
	c.slack.React(ctx, k.Channel, k.ThreadTS, "white_check_mark")
	c.sayIn(ctx, k.Channel, k.ThreadTS, ":white_check_mark: Checked by Phil: it works.")
	if channel != k.Channel || thread != k.ThreadTS {
		c.sayIn(ctx, channel, thread, fmt.Sprintf(":white_check_mark: <%s|%s> is marked as working.",
			c.slack.Permalink(ctx, k.Channel, k.ThreadTS), c.checkTitle(k)))
	}
	if _, err := gh.Comment(ctx, k.IssueRepo, k.Issue, "Checked live by Phil: it works."); err != nil {
		log.Printf("%s#%d: commenting: %v", k.IssueRepo, k.Issue, err)
	}
}

func (c *Coordinator) markWrong(ctx context.Context, k runlog.Checklist, channel, thread string) {
	if k.State == runlog.CheckFixing {
		c.sayIn(ctx, channel, thread, "A fix is already open for this: "+k.Followup)
		return
	}
	if !c.moveCheck(k, runlog.CheckWrong) {
		return
	}
	c.checkEvent(k, "check_wrong")
	c.sayIn(ctx, k.Channel, k.ThreadTS, "What's wrong? Reply in this thread, with a screenshot if it helps. I'll open a new request for the fix.")
	if channel != k.Channel || thread != k.ThreadTS {
		c.sayIn(ctx, channel, thread, fmt.Sprintf("What's wrong with it? Reply in <%s|its own thread> and I'll open a request for the fix.",
			c.slack.Permalink(ctx, k.Channel, k.ThreadTS)))
	}
}

// checkTitle is the request's title for a Slack link.
func (c *Coordinator) checkTitle(k runlog.Checklist) string {
	if t := c.log.RequestTitle(k.IssueRepo, k.Issue); t != "" {
		return linkText(t)
	}
	return fmt.Sprintf("%s#%d", k.IssueRepo, k.Issue)
}

// Typed answers to a checklist, for when typing is quicker than the buttons.
var (
	worksRE = regexp.MustCompile(`^((it |this |all |everything )?works?( great| fine| well)?|looks good|all good|lgtm|checked|:white_check_mark:|✅|:\+1:|👍)[.!\s]*$`)
	wrongRE = regexp.MustCompile(`(?is)^(?:something'?s wrong|wrong|broken|not working|(?:it |this )?(?:doesn'?t|does not) work)(?:[.!\s]*$|\s*[:,.\-–]\s*(.*)$)`)
)

// checkReply handles an owner's reply in a merged request's thread, and reports whether it did. A
// thread that isn't waiting on a check is left to Reply.
func (c *Coordinator) checkReply(channel, thread, user, ts, text string, files []slackbot.File) bool {
	if !c.cfg.IsOwner(user) || (text == "" && len(files) == 0) {
		return false
	}
	k, ok, err := c.log.ChecklistByThread(channel, thread)
	if err != nil {
		log.Printf("runlog: %v", err)
	}
	if !ok || (k.State != runlog.CheckPending && k.State != runlog.CheckWrong) {
		return false
	}
	t := strings.ReplaceAll(strings.TrimSpace(text), "’", "'")
	ctx := c.ctx
	if len(files) == 0 && worksRE.MatchString(strings.ToLower(t)) {
		go c.markWorks(ctx, k, channel, thread)
		return true
	}
	what := t
	if m := wrongRE.FindStringSubmatch(t); m != nil {
		what = strings.TrimSpace(m[1])
		if what == "" && len(files) == 0 {
			if k.State == runlog.CheckPending {
				go c.markWrong(ctx, k, channel, thread)
			}
			return true
		}
	} else if k.State == runlog.CheckPending {
		// Merged, not marked wrong: it could be a question or an unrelated thought, so don't guess.
		go c.sayIn(ctx, channel, thread, "This one has merged. Reply `works` if it does what you asked, or `wrong: ` and what's wrong, and I'll open a request for the fix. For anything else, mention me in a new message.")
		return true
	}
	go c.openFix(ctx, k, ts, what, files)
	return true
}

// openFix opens a new request for what's wrong with a merged one: a new message in the channel, as a
// split does, with its own thread and issue.
func (c *Coordinator) openFix(ctx context.Context, k runlog.Checklist, ts, what string, files []slackbot.File) {
	if !c.moveCheck(k, runlog.CheckFixing) {
		return
	}
	c.slack.React(ctx, k.Channel, ts, "eyes")
	if k.State == runlog.CheckPending {
		c.checkEvent(k, "check_wrong")
	}
	fail := func(why string) {
		if _, err := c.log.MoveCheck(k.IssueRepo, k.Issue, runlog.CheckFixing, runlog.CheckWrong); err != nil {
			log.Printf("runlog: %v", err)
		}
		c.sayIn(ctx, k.Channel, k.ThreadTS, ":warning: I couldn't open a request for the fix: "+firstLine(why)+". Reply again to retry.")
	}
	app := c.cfg.AppByChannel(k.Channel)
	if app == nil {
		fail("this channel's app is turned off")
		return
	}
	if what == "" {
		what = "(See the attached files.)"
	}
	key := fmt.Sprintf("%s#%d", k.IssueRepo, k.Issue)
	title := c.log.RequestTitle(k.IssueRepo, k.Issue)
	if title == "" {
		title = key
	}
	origin := c.slack.Permalink(ctx, k.Channel, k.ThreadTS)
	text := fmt.Sprintf("Fix: %s\n\n%s\n\nFound while checking %s on the live app after it merged.", title, what, key)
	post := fmt.Sprintf("Fix: %s\n\n%s\n\n_Found while checking <%s|%s> after it merged._", slackEscape.Replace(title), what, origin, key)
	nts, err := c.slack.Post(ctx, slackbot.Message{Channel: k.Channel, Text: post})
	if err != nil || nts == "" {
		fail(fmt.Sprintf("posting it: %v", err))
		return
	}
	nr, err := c.openRequest(ctx, app, k.Channel, nts, text, files, openOpts{from: fmt.Sprintf("Fix for %s.", key)})
	if err != nil {
		fail(err.Error())
		return
	}
	if err := c.log.SetFollowup(k.IssueRepo, k.Issue, nr.IssueURL); err != nil {
		log.Printf("runlog: %v", err)
	}
	c.sayIn(ctx, k.Channel, k.ThreadTS, fmt.Sprintf("Opened <%s|a request for the fix> (<%s|%s>). It carries on there.",
		c.slack.Permalink(ctx, k.Channel, nts), nr.IssueURL, nr.Key()))
	if _, err := gh.Comment(ctx, k.IssueRepo, k.Issue, "Checked live by Phil: something's wrong. Fix: "+nr.IssueURL); err != nil {
		log.Printf("%s: commenting: %v", key, err)
	}
}

// --- "what shipped today?" and "what needs checking?" ---

// period is the time a "what shipped" question asks about.
type period struct {
	from, to time.Time // to is zero for "until now"
	name     string
}

var (
	greeting   = regexp.MustCompile(`^(?:(?:hey|hi|hello|yo|ok|okay|so|please)[\s,!.]+)+`)
	questionRE = regexp.MustCompile(`^(?:(?:can|could|would) you )?(?:please )?(?:what|which|list|show|tell me what|give me|shipped|anything)\b`)
	wordRE     = regexp.MustCompile(`[a-z0-9']+`)
	daysRE     = regexp.MustCompile(`\b(\d{1,2})\s*d(?:ays?)?\b`)
	numberRE   = regexp.MustCompile(`^\d{1,2}d?$`)
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// Questions are matched by vocabulary: every word must be one a question like this uses, so a feature
// request that happens to mention shipping ("show what shipped on the orders page") is still a request.
var (
	shipVerbs    = wordSet("ship shipped merged released delivered")
	shippedWords = wordSet(`what what's whats which list show tell give me can could would you please features feature changes
		things stuff new all the did do does have has we i was were is got been get of in on for from over past last this
		since today yesterday day days week and how to them it with test check validate verify steps links anything
		requests`)
	checkVerbs = wordSet("check checked checking unchecked validate validated verify verified test tested")
	checkWords = wordSet(`what what's whats which list show tell give me can could you please features feature changes things
		stuff all the do does have has we i is are left still need needs needing to be been not yet haven't hasn't isn't anything
		waiting requests for`)
	pendingWords = wordSet("need needs needing left still have haven't hasn't unchecked not yet waiting")
)

// words returns a question's words, or nil if text isn't shaped like one.
func questionWords(text string) (string, []string) {
	t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(text), "’", "'"))
	t = greeting.ReplaceAllString(t, "")
	if strings.Contains(t, "\n") || len(t) > 160 || !questionRE.MatchString(t) {
		return "", nil
	}
	return t, wordRE.FindAllString(t, -1)
}

// shippedQuestion recognises "what shipped today?" and its variations: yesterday, this week, the last
// 3 days. Without a period it means today.
func (c *Coordinator) shippedQuestion(text string) (period, bool) {
	t, words := questionWords(text)
	asks := false
	for _, w := range words {
		if shipVerbs[w] {
			asks = true
		} else if !shippedWords[w] && !numberRE.MatchString(w) {
			return period{}, false
		}
	}
	if !asks {
		return period{}, false
	}
	now := c.now().In(c.cfg.Location())
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if m := daysRE.FindStringSubmatch(t); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 1 {
			return period{from: now.AddDate(0, 0, -n), name: fmt.Sprintf("in the last %d days", n)}, true
		}
	}
	switch {
	case slices.Contains(words, "yesterday"):
		return period{from: midnight.AddDate(0, 0, -1), to: midnight, name: "yesterday"}, true
	case slices.Contains(words, "week"):
		return period{from: now.AddDate(0, 0, -7), name: "in the last 7 days"}, true
	}
	return period{from: midnight, name: "today"}, true
}

// isToCheckQuestion recognises "what needs checking?", "what do I still need to check?" and the like.
func isToCheckQuestion(text string) bool {
	_, words := questionWords(text)
	check, pending := false, false
	for _, w := range words {
		if !checkVerbs[w] && !checkWords[w] {
			return false
		}
		check = check || checkVerbs[w]
		pending = pending || pendingWords[w]
	}
	return check && pending
}

func (c *Coordinator) postShipped(channel, ts string, p period) {
	ctx := c.ctx
	c.slack.React(ctx, channel, ts, "eyes")
	merged, err := c.log.MergedSince(p.from)
	if err != nil {
		log.Printf("what shipped: %v", err)
		c.sayIn(ctx, channel, ts, ":warning: I couldn't read what shipped: "+firstLine(err.Error()))
		return
	}
	if !p.to.IsZero() {
		merged = slices.DeleteFunc(merged, func(m runlog.MergedRequest) bool { return !m.MergedAt.Before(p.to) })
	}
	if len(merged) == 0 {
		c.sayIn(ctx, channel, ts, "Nothing shipped "+p.name+"."+c.toCheckHint())
		return
	}
	c.postMerged(ctx, channel, ts, fmt.Sprintf("*%s shipped %s.*", count(len(merged), "request"), p.name), merged)
}

func (c *Coordinator) postToCheck(channel, ts string) {
	ctx := c.ctx
	c.slack.React(ctx, channel, ts, "eyes")
	open, err := c.log.Unchecked()
	if err != nil {
		log.Printf("what needs checking: %v", err)
		c.sayIn(ctx, channel, ts, ":warning: I couldn't read what needs checking: "+firstLine(err.Error()))
		return
	}
	if len(open) == 0 {
		c.sayIn(ctx, channel, ts, "Nothing is waiting to be checked.")
		return
	}
	c.postMerged(ctx, channel, ts, "*Merged and not checked yet: "+strconv.Itoa(len(open))+".*", open)
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// toCheckHint says how many merged requests nobody has checked, or "".
func (c *Coordinator) toCheckHint() string {
	open, err := c.log.Unchecked()
	if err != nil {
		log.Printf("unchecked: %v", err)
	}
	if len(open) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s merged and not checked yet: ask me `what needs checking?`", count(len(open), "request"))
}

// postMerged answers with a summary, then each unchecked request in its own message with its steps
// and buttons, then the rest as a list.
func (c *Coordinator) postMerged(ctx context.Context, channel, ts, head string, merged []runlog.MergedRequest) {
	var detail, rest []runlog.MergedRequest
	n := 0
	for _, m := range merged {
		if m.Check == runlog.CheckPending || m.Check == runlog.CheckWrong {
			n++
			if len(detail) < maxShippedDetail {
				detail = append(detail, m)
				continue
			}
		}
		rest = append(rest, m)
	}
	switch {
	case n == 0:
		head += " Nothing here is waiting for you to check it."
	case n > len(detail):
		head += fmt.Sprintf(" %d to check: the newest %d are below with their steps.", n, len(detail))
	default:
		head += fmt.Sprintf(" %d to check, below with the steps.", n)
	}
	c.sayIn(ctx, channel, ts, head)
	for _, m := range detail {
		h := c.mergedLine(ctx, m)
		if m.Check == runlog.CheckWrong {
			h += "\nYou marked it as wrong: reply in its thread with what's wrong."
		}
		owner, admin := c.ownerNames()
		parts := append([]string{h}, listParts(planSteps(m.Steps), m.Steps, m.URL, owner, admin)...)
		c.postChecklist(ctx, channel, ts, parts, fmt.Sprintf("%s#%d", m.IssueRepo, m.Issue))
	}
	// Lines are packed under Slack's limit, so a long week isn't cut off.
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			c.sayIn(ctx, channel, ts, strings.TrimSpace(b.String()))
			b.Reset()
		}
	}
	for _, m := range rest {
		line := "• " + c.mergedLine(ctx, m) + checkNote(m.Check) + "\n"
		if b.Len()+len(line) > 3000 {
			flush()
		}
		b.WriteString(line)
	}
	flush()
}

// checkNote says where a request's check stands, for a list.
func checkNote(state string) string {
	switch state {
	case runlog.CheckPending:
		return ", not checked yet"
	case runlog.CheckWorks:
		return ", checked: works"
	case runlog.CheckWrong:
		return ", checked: something's wrong"
	case runlog.CheckFixing:
		return ", a fix is open"
	case runlog.CheckNotNeeded:
		return ", no check needed"
	}
	return ""
}

func linkText(title string) string {
	return strings.ReplaceAll(slackEscape.Replace(oneLine(title, 80)), "|", "¦")
}

// mergedLine is a merged request's title linked to its thread, its app and when it merged.
func (c *Coordinator) mergedLine(ctx context.Context, m runlog.MergedRequest) string {
	link := c.threadLink(ctx, m.IssueRepo, m.Issue)
	if link == "" {
		link = m.URL
	}
	return fmt.Sprintf("*<%s|%s>* (%s), merged %s", link, linkText(m.Title), c.appName(m.App),
		m.MergedAt.In(c.cfg.Location()).Format("Jan 2 15:04"))
}
