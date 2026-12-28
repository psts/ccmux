package taskq

import (
	"fmt"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// Edit is a change to a task a lens or a session asks for. A nil field is
// left alone. Plans belong to parts: EditPlan changes those.
type Edit struct {
	Title  *string `json:"title"`
	Status *string `json:"status"`
	// AfterIDs replaces the tasks it starts after; an empty list clears them.
	AfterIDs *[]int64 `json:"afterIds"`
}

// Apply checks e against the task and the whole list and returns the task
// as it would be saved. It changes nothing on a refusal.
func (r Rules) Apply(t store.Task, all []store.Task, e Edit) (store.Task, error) {
	if e.Title != nil && !Editable(t.Status) {
		return t, fmt.Errorf("task #%d is %s; only a planning or waiting task can be edited", t.ID, t.Status)
	}
	if e.AfterIDs != nil && !Orderable(t.Status) {
		return t, fmt.Errorf("task #%d is %s; what it starts after can no longer change", t.ID, t.Status)
	}
	next, err := applyFields(t, all, e)
	if err != nil {
		return t, err
	}
	if e.Status != nil && *e.Status != t.Status {
		return r.moveTo(next, all, *e.Status)
	}
	return next, nil
}

// applyFields applies the title and "starts after" parts of e.
func applyFields(t store.Task, all []store.Task, e Edit) (store.Task, error) {
	next := t
	if e.Title != nil {
		next.Title = strings.TrimSpace(*e.Title)
		if err := CheckTitle(next.Title); err != nil {
			return t, err
		}
	}
	if e.AfterIDs != nil {
		afters := AfterList(*e.AfterIDs)
		if err := CheckAfter(all, t.ID, afters); err != nil {
			return t, err
		}
		next.AfterIDs = afters
	}
	return next, nil
}

// moveTo checks and makes a status change. A task put back in the queue has
// its "starts after" checked again (the task it waited for may have been
// cancelled meanwhile) and loses the note on why it stopped.
func (r Rules) moveTo(t store.Task, all []store.Task, to string) (store.Task, error) {
	if !r.CanMove(t.Status, to) {
		return t, r.moveRefusal(t, to)
	}
	if to == Waiting {
		if err := CheckAfter(all, t.ID, t.AfterIDs); err != nil {
			return t, fmt.Errorf("%w; change what it starts after first", err)
		}
	}
	if t.Status == Cancelled {
		t.Note = ""
	}
	t.Status = to
	return t, nil
}

// EditPlan changes a part's plan while its task has not started.
func EditPlan(t store.Task, p store.Part, plan string) (store.Part, error) {
	if !Editable(t.Status) {
		return p, fmt.Errorf("task #%d is %s; plans change only before it starts", t.ID, t.Status)
	}
	if err := CheckPlan(plan); err != nil {
		return p, err
	}
	p.Plan = plan
	return p, nil
}

// EditRun marks a part hard or normal (WithRun) while its task has not
// started: a worker already at work keeps the model it was started with.
func EditRun(t store.Task, p store.Part, hard bool) (store.Part, error) {
	if !Editable(t.Status) {
		return p, fmt.Errorf("task #%d is %s; what a part is built with changes only before it starts", t.ID, t.Status)
	}
	return WithRun(p, hard), nil
}

// EditSDK sets a part's builder SDK ("" for the queue's default, "claude", or
// "antigravity") before its task starts or while the part is failed (before
// retry). A worker already running keeps the SDK it was started with.
func EditSDK(t store.Task, p store.Part, sdk string) (store.Part, error) {
	sdk = strings.TrimSpace(sdk)
	if sdk != "" && sdk != store.SDKClaude && sdk != store.SDKAntigravity {
		return p, fmt.Errorf("unsupported builder sdk: %s", sdk)
	}
	canRetry := p.Status == Failed && (t.Status == Running || t.Status == NeedsYou)
	if !Editable(t.Status) && !canRetry {
		return p, fmt.Errorf("task #%d is %s; a part's SDK changes only before it starts or before a retry", t.ID, t.Status)
	}
	return WithRunSDK(p, IsHard(p), sdk), nil
}

// Retry puts a failed part of a started task back to start again.
func Retry(t store.Task, p store.Part) (store.Part, error) {
	if p.Status != Failed || (t.Status != Running && t.Status != NeedsYou) {
		return p, fmt.Errorf("only a failed part of a running task can be retried")
	}
	p.Status, p.Note, p.ForYou = Pending, "", nil
	return p, nil
}

// RetryTask is what Retry on part p does to its feature, given all its
// parts. While another part is at work or asking a person, only p goes back
// to start (it waits for a slot unless the feature holds one). When every
// unbuilt part has failed, the feature goes back in the queue as Waiting
// with each failed part to start again: it then shows, and starts, as a
// waiting task when its window has a slot free. The worktree is kept, so a
// restarted part carries on from its work.
func RetryTask(t store.Task, mine []store.Part, p store.Part) (store.Task, []store.Part, error) {
	next, err := Retry(t, p)
	if err != nil {
		return t, nil, err
	}
	var again []store.Part
	for _, o := range mine {
		switch o.Status {
		case Running, NeedsYou:
			return t, []store.Part{next}, nil
		case Failed:
			o.Status, o.Note, o.ForYou = Pending, "", nil
			again = append(again, o)
		}
	}
	t.Status, t.Note = Waiting, ""
	return t, again, nil
}

// Requeued returns the parts to start again when a cancelled task goes back
// in the queue: every part not already built. A built part stays built.
func Requeued(parts []store.Part) []store.Part {
	var out []store.Part
	for _, p := range parts {
		if p.Status != Ready && p.Status != Pending {
			p.Status, p.Note, p.ForYou = Pending, "", nil
			out = append(out, p)
		}
	}
	return out
}
