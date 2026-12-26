package factory

import (
	"encoding/json"
	"strings"
	"testing"
)

// The rules planSteps enforces (R2, R4, R6, R7, R8, R11, R16), step by step. Made-up steps only.
func TestPlanSteps(t *testing.T) {
	step := func(owner, do, expect string, extra ...string) string {
		s := map[string]string{"owner": owner, "do": do, "expect": expect}
		for i := 0; i+1 < len(extra); i += 2 {
			s[extra[i]] = extra[i+1]
		}
		b, _ := json.Marshal(s)
		return string(b)
	}
	look := func(do string) string { return step("owner", do, "It shows") }
	type want struct{ owner, admin, tests, unowned, overCap, unsafe, incomplete int }
	for name, tc := range map[string]struct {
		steps []string
		want  want
	}{
		"one look":                {[]string{look("Open the Widgets page")}, want{owner: 1}},
		"empty owner":             {[]string{step("", "Open the page", "ok")}, want{unowned: 1}},
		"unknown owner":           {[]string{step("somebody", "Open the page", "ok")}, want{unowned: 1}},
		"owner in capitals":       {[]string{step(" Owner ", "Open the page", "ok")}, want{owner: 1}},
		"tests with a test":       {[]string{step("tests", "Sorts", "sorted", "test", "TestSort")}, want{tests: 1}},
		"tests without a test":    {[]string{step("tests", "Sorts", "sorted")}, want{unowned: 1}},
		"admin may run commands":  {[]string{step("admin", "Run `systemctl status x`", "active")}, want{admin: 1}},
		"five looks":              {[]string{look("One"), look("Two"), look("Three"), look("Four"), look("Five")}, want{owner: 3, overCap: 2}},
		"backticks, host work":    {[]string{look("Run `systemctl status x`")}, want{admin: 1}},
		"ssh to a host":           {[]string{look("ssh into the box and check")}, want{admin: 1}},
		"an address":              {[]string{look("Open 10.0.0.5 in a browser")}, want{admin: 1}},
		"migration":               {[]string{look("Apply the migration")}, want{admin: 1}},
		"restart":                 {[]string{look("Restart the app")}, want{admin: 1}},
		"API path":                {[]string{look("Read GET /api/orders")}, want{unowned: 1}},
		"API path without method": {[]string{look("Open /api/orders in the browser")}, want{unowned: 1}},
		"file name":               {[]string{look("Read config.yaml")}, want{unowned: 1}},
		"once it deploys is fine": {[]string{look("Open the Orders page once it deploys")}, want{owner: 1}},
		"page path is fine":       {[]string{look("Open the /inventory page")}, want{owner: 1}},
		"price at $5 is fine":     {[]string{step("owner", "Open the Widget card", "It shows $5")}, want{owner: 1}},
		"changes a price":         {[]string{look("Change the price to $5")}, want{unsafe: 1}},
		"buys":                    {[]string{look("Buy the first card")}, want{unsafe: 1}},
		"change with undo":        {[]string{step("owner", "Change the price to $5", "It shows $5", "changes", "The price", "undo", "Set it back")}, want{owner: 1}},
		"change without undo":     {[]string{step("owner", "Change the price to $5", "It shows $5", "changes", "The price")}, want{unsafe: 1}},
		"no expect":               {[]string{step("owner", "Open the page", "")}, want{incomplete: 1}},
		"a dropped step frees a place": {[]string{step("", "x", "y"), look("One"), look("Read config.yaml"), look("Two"), look("Three")},
			want{owner: 3, unowned: 2}},
	} {
		if tc.steps == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			p := planSteps("[" + strings.Join(tc.steps, ",") + "]")
			got := want{len(p.owner), len(p.admin), len(p.tests), p.unowned, p.overCap, p.unsafeChange, p.incomplete}
			if got != tc.want || p.legacy || p.empty {
				t.Errorf("got %+v (legacy %v, empty %v), want %+v", got, p.legacy, p.empty, tc.want)
			}
		})
	}
	if p := planSteps(`[{"do":"Run ` + "`x`" + `","expect":"y"}]`); !p.legacy || p.notNeeded() {
		t.Errorf("a step without an owner key: %+v", p)
	}
	if p := planSteps(""); !p.empty || p.legacy || p.notNeeded() {
		t.Errorf("no steps: %+v", p)
	}
	if p := planSteps(`[{"owner":"admin","do":"x","expect":"y"}]`); !p.notNeeded() {
		t.Errorf("admin only should need no check: %+v", p)
	}
	if p := planSteps(`[{"owner":"owner","do":"Open five","expect":"y"},{"owner":"owner","do":"Open one","expect":"y"}]`); p.owner[0].Do != "Open five" {
		t.Errorf("order not kept: %+v", p.owner)
	}
}

// R1: saveSteps keeps every step's owner, "" when it gave none, and the new fields.
func TestSaveStepsKeepsOwners(t *testing.T) {
	e := newFlow(t, nil, checkRun(nil))
	r := &Request{App: &e.cfg.Apps[0], Issue: 7}
	e.c.saveSteps(r, stepsJSON(`[{"owner":"Admin","do":"Run x","expect":"ok"},{"do":"Open the page","expect":"ok"},
		{"owner":"tests","do":"Sorts","expect":"sorted","test":"TestSort"},{"owner":"owner","do":"Change it","expect":"ok","changes":"The price","undo":"Set it back"}]`))
	k := e.check(7)
	for _, want := range []string{`"owner":"admin"`, `{"owner":"","do":"Open the page"`, `"test":"TestSort"`, `"changes":"The price","undo":"Set it back"`} {
		if !strings.Contains(k.Steps, want) {
			t.Errorf("saved steps lack %s: %s", want, k.Steps)
		}
	}
	if p := planSteps(k.Steps); p.legacy {
		t.Errorf("new steps read as legacy: %s", k.Steps)
	}
}
