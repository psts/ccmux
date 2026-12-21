package taskq

import (
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// quietRig is a rig with one part at work, already asked to report, whose
// answering turn has just ended. works is what its session says of its
// background work, asked how often it was asked.
type quietRig struct {
	*rig
	id    int64
	pane  string
	works bool
	asked int
}

func newQuietRig(t *testing.T) *quietRig {
	q := &quietRig{rig: newRig(t)}
	q.r.Working = func(pane string) bool {
		if pane != q.pane {
			t.Fatalf("asked about pane %q, want %q", pane, q.pane)
		}
		q.asked++
		return q.works
	}
	q.feature(1, 0, "app")
	q.tick()
	p := q.partsOf(1)[0]
	q.id, q.pane = p.ID, p.PaneID
	return q
}

func (q *quietRig) turnEnds() {
	q.host.panes[q.pane] = PaneState{Attention: model.AttentionDone, Reason: model.ReasonFinished, At: q.now.UnixMilli()}
}

func (q *quietRig) after(d time.Duration) store.Part {
	q.now = q.now.Add(d)
	q.tick()
	return q.st.part(q.id)
}

func (q *quietRig) nudged(t *testing.T) {
	t.Helper()
	q.turnEnds()
	if got := q.after(QuietLimit + time.Minute); got.Status != Running || got.Note != noteNudged {
		t.Fatalf("quiet once = %s %q, want asked to report", got.Status, got.Note)
	}
	q.turnEnds()
}

// Task #363: a builder waited for its teammate's commit with a background
// command and was shown as needing a person. It is asked to report once,
// also with work running (a dev server looks the same), then left alone
// while that runs, and is a person's after WaitLimit.
func TestABuilderWaitingInTheBackgroundIsLeftAlone(t *testing.T) {
	q := newQuietRig(t)
	q.works = true
	q.nudged(t)
	if q.asked != 0 {
		t.Fatal("the reminder waited for the background work")
	}
	if got := q.after(QuietLimit + time.Minute); got.Status != Running || q.st.task(1).Status != Running {
		t.Fatalf("waiting = %s %q, want running", got.Status, got.Note)
	}
	q.after(15 * time.Second)
	q.after(15 * time.Second)
	if q.asked != 1 {
		t.Fatalf("asked %d times within a minute, want 1", q.asked)
	}
	if got := q.after(time.Hour); got.Status != Running || q.asked != 2 {
		t.Fatalf("an hour on = %s, asked %d times", got.Status, q.asked)
	}
	if got := q.after(time.Hour); got.Status != NeedsYou || got.Note != noteQuiet {
		t.Fatalf("past the limit = %s %q, want needs you", got.Status, got.Note)
	}
	if n := len(q.host.told[q.pane]); n != 1 {
		t.Fatalf("reminded %d times, want 1", n)
	}
}

// Work that ended without waking it: the person hears within a minute or so.
func TestABuilderWhoseBackgroundWorkEndedNeedsAPerson(t *testing.T) {
	q := newQuietRig(t)
	q.works = true
	q.nudged(t)
	q.after(QuietLimit + time.Minute)
	q.works = false
	if got := q.after(workedFor + time.Second); got.Status != NeedsYou || got.Note != noteQuiet {
		t.Fatalf("its work ended = %s %q, want needs you", got.Status, got.Note)
	}
}

// A teammate's message started a turn in a part called quiet, and the turn
// was over before the next pass. The part is at work again, with no second
// reminder, and a person's again if it goes quiet once more.
func TestANewTurnClearsTheQuietMark(t *testing.T) {
	q := newQuietRig(t)
	q.nudged(t)
	if got := q.after(QuietLimit + time.Minute); got.Status != NeedsYou {
		t.Fatalf("quiet twice = %s, want needs you", got.Status)
	}
	if got := q.after(time.Minute); got.Status != NeedsYou {
		t.Fatalf("no new sign = %s, want needs you", got.Status)
	}
	q.turnEnds()
	if got := q.after(5 * time.Second); got.Status != Running || q.st.task(1).Status != Running {
		t.Fatalf("after a new turn = %s, want running", got.Status)
	}
	if got := q.after(QuietLimit); got.Status != NeedsYou || len(q.host.told[q.pane]) != 1 {
		t.Fatalf("quiet again = %s, reminded %d times; want needs you, 1", got.Status, len(q.host.told[q.pane]))
	}
}

func TestJudge_WhatClearsAQuietMark(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 47, 0, 0, time.UTC)
	at := now.Add(-time.Minute).UnixMilli()
	cases := []struct {
		name, note string
		st         PaneState
		want, left string
	}{
		{"a turn runs", noteQuiet, PaneState{Attention: model.AttentionRunning, At: at}, Running, noteNudged},
		{"never answered the reminder, then a turn ended", noteUnanswered, PaneState{Attention: model.AttentionDone, At: at}, Running, noteNudged},
		{"a person typed", noteQuiet, PaneState{Attention: model.AttentionIdle, At: at}, Running, ""},
		{"it asks a question", noteQuiet, PaneState{Attention: model.AttentionNeedsInput, Reason: model.ReasonQuestion, At: at}, NeedsYou, noteQuiet},
		{"its own stuck report stands", "need a key", PaneState{Attention: model.AttentionDone, At: at}, NeedsYou, "need a key"},
	}
	for _, c := range cases {
		p := store.Part{Status: NeedsYou, PaneID: "p", Note: c.note, UpdatedAt: now.Add(-5 * time.Minute).UnixMilli()}
		if got, _ := Judge(p, c.st, true, now); got.Status != c.want || got.Note != c.left {
			t.Errorf("%s: %s %q, want %s %q", c.name, got.Status, got.Note, c.want, c.left)
		}
	}
}
