package taskq

import (
	"log"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// WaitLimit is how long a builder that was asked to report may sit with
	// background work running before its part asks for a person. Such a
	// builder is most often waiting for a teammate's commit with a command
	// that ends when it comes. It is a limit and not a pass, because a dev
	// server it left running looks exactly the same from here.
	WaitLimit = 2 * time.Hour
	// workedFor is how long an answer "yes, it runs" is trusted: asking
	// reads the session's whole conversation, under the queue's lock.
	workedFor = time.Minute
)

// quiet decides what a worker that ended its turn long ago without
// reporting gets: was is the part at work, next is what Judge made of it.
// First it is asked to report. After that it is left alone while background
// work of its own runs, for WaitLimit from its turn's end, and then it is
// the person's. The reminder comes first whatever runs: a builder that is
// done and forgot to report often has a dev server up. Under the lock.
func (r *Runner) quiet(was, next store.Part, st PaneState, now time.Time) (store.Part, bool) {
	if was.Note != noteNudged {
		return r.nudge(was, next), true
	}
	if now.Sub(time.UnixMilli(st.At)) <= WaitLimit && r.working(was, now) {
		return was, false
	}
	delete(r.worked, was.ID)
	return next, true
}

// working asks whether part p's builder has background work running, at most
// once per workedFor. Under the lock.
func (r *Runner) working(p store.Part, now time.Time) bool {
	if at, ok := r.worked[p.ID]; ok && now.Sub(at) < workedFor {
		return true
	}
	if r.Working == nil || !r.Working(p.PaneID) {
		return false
	}
	if r.worked == nil {
		r.worked = map[int64]time.Time{}
	}
	r.worked[p.ID] = now
	return true
}

// nudge stands between a quiet worker and a person, once per run of a
// part: was is the part at work, quiet is what Judge made of it (waiting on
// a person, "stopped without reporting"). The first time, the worker is
// asked over the bus to report and the part stays at work, marked as
// asked; the message counts as a prompt, so its old Stop no longer reads
// as quiet. A worker nobody can reach is the person's. Under the lock.
func (r *Runner) nudge(was, quiet store.Part) store.Part {
	if err := r.Host.TellWorker(was.PaneID, "", nudgeText(was.TaskID)); err != nil {
		log.Printf("tasks: #%d part in %s stopped without reporting and could not be asked: %v", was.TaskID, was.RepoPath, err)
		return quiet
	}
	was.Note = noteNudged
	return was
}
