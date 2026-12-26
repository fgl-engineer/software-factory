package factory

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// A plan is a set of requests Phil has already broken down, posted at once: in the message, or in a
// Markdown or text file attached to it.
//
//	Plan: Inventory rework
//	After: #12                 (optional: every part waits for this)
//	Priority: high             (optional: every part's level, unless it sets its own)
//
//	Part 1: Clean up the page
//	What to do, in any words.
//
//	Part 2: Prices from the new source
//	After: 1, #13              (optional: parts of this plan, or other requests)
//	Priority: low              (optional: this part's level)
//	What to do.
//
// It's read by code, not by a role, so each part is posted word for word and costs nothing. From there
// it's a split (split.go) waiting to be approved.

// maxPlan keeps a plan within a GitHub issue's body.
const maxPlan = 60000

var (
	planHeadRE = regexp.MustCompile(`(?i)^[#*_\s]*plan\b[*_\s]*(?::\s*(.*?))?[*_\s]*$`)
	partHeadRE = regexp.MustCompile(`(?i)^[#*_\s]*part\s+(\d+)[*_\s]*[:.–—-]\s*(.+?)[*_\s]*$`)
	planNoneRE = regexp.MustCompile(`(?i)^(none|nothing|-)$`)
)

// parsePlan reads a plan. ok is false when the text isn't one (an ordinary request); err says what
// to fix in one that is.
func parsePlan(repo, text string) (title string, p *splitPlan, ok bool, err error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	m := planHeadRE.FindStringSubmatch(lines[0])
	if m == nil {
		return "", nil, false, nil
	}
	title = strings.TrimSpace(m[1])
	p = &splitPlan{Plan: true}
	var bodies [][]string
	for _, l := range lines[1:] {
		if h := partHeadRE.FindStringSubmatch(l); h != nil {
			n, _ := strconv.Atoi(h[1])
			if n != len(p.Features)+1 {
				return title, nil, true, fmt.Errorf("the parts must be numbered 1, 2, 3 in order: found part %s after part %d", h[1], len(p.Features))
			}
			p.Features = append(p.Features, splitFeature{Title: h[2]})
			bodies = append(bodies, nil)
			continue
		}
		if len(bodies) == 0 {
			if pl := priorityLineRE.FindStringSubmatch(l); pl != nil {
				level, ok := parseLevel(pl[1])
				if !ok {
					return title, nil, true, fmt.Errorf("I can't read %q above part 1: it takes `Priority: high`, `normal` or `low`", strings.TrimSpace(l))
				}
				p.Priority = level
				continue
			}
			if a := afterLineRE.FindStringSubmatch(l); a != nil {
				refs, isRefs := parseRefs(repo, a[1])
				if !isRefs {
					return title, nil, true, fmt.Errorf("I can't read %q above part 1: it takes requests, like `After: #12, #13`", strings.TrimSpace(l))
				}
				p.After = appendNew(p.After, refs...)
			}
			continue
		}
		i := len(bodies) - 1
		if len(bodies[i]) == 0 && strings.TrimSpace(l) == "" {
			continue
		}
		if pl := priorityLineRE.FindStringSubmatch(l); pl != nil && len(bodies[i]) == 0 {
			level, ok := parseLevel(pl[1])
			if !ok {
				return title, nil, true, fmt.Errorf("I can't read %q in part %d: it takes `Priority: high`, `normal` or `low`", strings.TrimSpace(l), i+1)
			}
			if level == "" {
				level = prioNormal // kept, so it overrides the plan's default
			}
			p.Features[i].Priority = level
			continue
		}
		if a := afterLineRE.FindStringSubmatch(l); a != nil && len(bodies[i]) == 0 {
			if planNoneRE.MatchString(a[1]) {
				continue
			}
			refs, parts, isList := parseAfter(repo, a[1])
			if !isList {
				return title, nil, true, fmt.Errorf("I can't read %q in part %d: it takes parts and requests, like `After: 1, #12`", strings.TrimSpace(l), i+1)
			}
			for _, n := range parts {
				if n < 1 || n > i {
					return title, nil, true, fmt.Errorf("part %d can't come after part %d: only after an earlier one", i+1, n)
				}
			}
			p.Features[i].After, p.Features[i].Refs = parts, refs
			continue
		}
		bodies[i] = append(bodies[i], l)
	}
	if len(p.Features) == 0 {
		return "", nil, false, nil
	}
	if len(p.Features) < 2 {
		return title, nil, true, fmt.Errorf("a plan needs two or more parts")
	}
	for i := range p.Features {
		if p.Features[i].Request = strings.TrimSpace(strings.Join(bodies[i], "\n")); p.Features[i].Request == "" {
			return title, nil, true, fmt.Errorf("part %d has no text", i+1)
		}
	}
	return title, p, true, nil
}

// planText is the plan in a message: its text, or the text file attached to a message that only
// says "plan". It returns "" when there's none.
func (c *Coordinator) planText(ctx context.Context, text string, files []slackbot.File) string {
	head := planHeadRE.MatchString(firstLine(text))
	if head && (partCount(text) > 0 || len(files) == 0) {
		return text
	}
	dl, _ := c.slack.(Downloader)
	if dl == nil || (!head && strings.TrimSpace(text) != "") {
		return ""
	}
	for _, f := range files {
		name := strings.ToLower(f.Name)
		if f.Size > maxPlan || !(strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".txt")) {
			continue
		}
		var b bytes.Buffer
		if err := dl.Download(ctx, f.URL, maxPlan, &b); err != nil {
			log.Printf("reading a plan from %q: %v", f.Name, err)
			continue
		}
		s := strings.TrimSpace(strings.TrimPrefix(b.String(), "\ufeff"))
		if planHeadRE.MatchString(firstLine(s)) {
			return s
		}
		if head && partCount(s) > 0 {
			return strings.TrimSpace(text) + "\n\n" + s
		}
	}
	return ""
}

func partCount(text string) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		if partHeadRE.MatchString(l) {
			n++
		}
	}
	return n
}

// newPlan opens a message that is a plan, or says what's wrong with it. It reports whether it was one.
func (c *Coordinator) newPlan(ctx context.Context, app *config.App, channel, ts, text string, files []slackbot.File) bool {
	text = c.planText(ctx, text, files)
	if text == "" {
		return false
	}
	title, p, ok, err := parsePlan(app.IssueRepo, text)
	if !ok {
		return false
	}
	if err == nil && len(text) > maxPlan {
		err = fmt.Errorf("it's over %d characters: post it as two plans", maxPlan)
	}
	if err == nil {
		all := slices.Clone(p.After)
		for _, f := range p.Features {
			all = appendNew(all, f.Refs...)
		}
		for _, k := range all {
			if c.log.RequestOutcome(keyParts(k)) == "" {
				err = fmt.Errorf("I don't have a request %s", k)
				break
			}
		}
	}
	if err != nil {
		_, _ = c.slack.Post(ctx, slackbot.Message{Channel: channel, ThreadTS: ts,
			Text: ":warning: I couldn't use this plan, so nothing was opened: " + err.Error() + ". Fix it and post it again."})
		return true
	}
	if title == "" {
		title = fmt.Sprintf("%d requests", len(p.Features))
	}
	_, _ = c.openRequest(ctx, app, channel, ts, text, nil, openOpts{plan: p, title: "Plan: " + title, priority: p.Priority})
	return true
}
