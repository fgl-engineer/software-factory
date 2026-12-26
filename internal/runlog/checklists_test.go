package runlog

import (
	"testing"
	"time"
)

// R12, R16: AskCheck sets the state it's given only on a checklist without one, and Unchecked leaves
// out requests that need no check.
func TestAskCheckStates(t *testing.T) {
	l, err := Open(t.TempDir(), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	for n := 1; n <= 2; n++ {
		if err := l.AddRequest("a", "o/app", n, "https://github.com/o/app/issues/1", "One", now); err != nil {
			t.Fatal(err)
		}
		if err := l.Merged("o/app", n, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.AskCheck("o/app", 1, "C1", "1.1", CheckPending); err != nil {
		t.Fatal(err)
	}
	if err := l.AskCheck("o/app", 2, "C1", "2.1", CheckNotNeeded); err != nil {
		t.Fatal(err)
	}
	// Asked again (a second poll, say): the state already set is kept.
	if err := l.AskCheck("o/app", 1, "C1", "1.1", CheckNotNeeded); err != nil {
		t.Fatal(err)
	}
	if k, _, _ := l.Checklist("o/app", 1); k.State != CheckPending {
		t.Errorf("#1 state %q, want pending", k.State)
	}
	if k, _, _ := l.Checklist("o/app", 2); k.State != CheckNotNeeded {
		t.Errorf("#2 state %q, want not_needed", k.State)
	}
	open, err := l.Unchecked()
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].Issue != 1 {
		t.Errorf("Unchecked = %+v, want only #1", open)
	}
	if k, ok, _ := l.ChecklistByThread("C1", "2.1"); !ok || k.State != CheckNotNeeded {
		t.Errorf("by thread: %+v %v", k, ok)
	}
}
