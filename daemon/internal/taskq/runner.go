package taskq

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// Store is the slice of the registry the runner needs.
type Store interface {
	Tasks() ([]store.Task, error)
	Parts() ([]store.Part, error)
	SaveTask(store.Task) (bool, error)
	SavePart(store.Part) (bool, error)
	// SaveSendBack writes a task, its part and the notice to the part's
	// worker, all or none (sendback.go); the two after it are the outbox
	// that notice is delivered from (notices.go).
	SaveSendBack(store.Task, store.Part, store.TaskNotice) (bool, error)
	WaitingTaskNotices() ([]store.TaskNotice, error)
	EndTaskNotice(id string, sentAt int64, failed string) error
	PruneTaskNotices(beforeMillis int64) error
	// The settings hold each window's drain mark (filer.go).
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
}

// Host is the daemon the workers run on: it finds a repo's session, clears
// a worktree of past workers, starts a part's builder, reads its pane back,
// and tells the lenses something changed.
//
// A builder is a Claude session in a service of its own (launch.go
// Builder), a member of the task's thread; StartBuilder returns the pane id
// it is known by everywhere else here. A worker started before builders
// were sessions is a tmux pane, and TaskPane, ClearTaskFolder and
// TellWorker serve both.
type Host interface {
	TaskWorkspace(repo, windowID string) (string, error)
	ClearTaskFolder(dir string) error
	StartBuilder(Builder) (paneID string, err error)
	TaskPane(paneID string) (PaneState, bool)
	TasksChanged()
	// TaskHostnames, SetTaskRoutes and DevDomain serve the workers' own dev
	// servers (serve.go).
	TaskHostnames(repo, windowID string) ([]model.Hostname, error)
	SetTaskRoutes(routes map[string]int)
	// SetTaskServers says whose server each task port is: port -> the pane
	// of the builder that runs it, for every open part, the whole truth at
	// every pass. The host makes a walled builder's ports answer on this
	// machine (devhost.Relay); an open builder's already do.
	SetTaskServers(servers map[int]string)
	DevDomain() string
	// TellWorker sends text to the Claude in a worker's pane over the bus,
	// and errors when no Claude there can hear it. msgID is the message's
	// fixed id, "" for none: said again under the same id it is heard once
	// (notices.go).
	TellWorker(paneID, msgID, text string) error
	// TellFiler sends text to the session that filed a task in windowID:
	// filerPane is that session's pane id when known (non-empty for threads,
	// main and terminal sessions; empty for planners and older tasks). When
	// filerPane is empty or that session has ended, filer (store.Task.FiledBy)
	// reaches the repo's main session on the bus. quiet is a notice that wakes
	// nobody; otherwise the message wakes it. msgID is the message's fixed id:
	// said again under it, it is heard once (filer.go).
	TellFiler(windowID, filer, filerPane, msgID, text string, quiet bool) error
}

// Runner starts waiting tasks while slots are free (a slot is a feature:
// every part of it starts at once, and it keeps the slot until it is
// merged), keeps each part's status true to its pane, and each task's
// status true to its parts. It decides under Lock,
// the lock the lens and tool routes take, so a person's edit and the runner
// never interleave; the slow part of a start (git, a new pane) runs outside
// it, so a worker's report never waits on another part's checkout.
type Runner struct {
	Store    Store
	Host     Host
	Git      Git
	MergeGit MergeGit
	// Jobs runs a built feature's merge and its tidy-up, each as a job in
	// its own service (mergejob.go). Nil on a daemon that runs no jobs, with
	// JobsOff saying why: built features then wait and say so.
	Jobs    Jobs
	JobsOff string
	// BuildersOff says why this daemon starts no builders ("" when it does):
	// builders are Claude sessions in services of their own, and a host
	// without them builds nothing. Waiting tasks then wait and say so.
	BuildersOff string
	// CheckLine is how long one line of a repo's checks may run in a merge's
	// job; 0 is twenty minutes.
	CheckLine time.Duration
	Lock      sync.Locker
	Slots     int // features running at once in a window with no number of its own
	// WindowSlots returns the windows that have their own number, window id
	// -> features at once (0 holds that window's queue). Nil means every
	// window runs Slots. An error starts nothing new that pass: falling back
	// to Slots would start a task in a window someone paused.
	WindowSlots func() (map[string]int, error)
	// TotalSlots returns the most features at once across every window, 0
	// for no cap. Nil means no cap. An error starts nothing new that pass.
	TotalSlots func() (int, error)
	// BuilderSDK returns the Settings -> Tasks builder mode for parts with
	// no explicit SDK: "filer" (each part follows the session that filed
	// it), "claude", "antigravity", "opencode" or "codex" (always that one);
	// RunForWithDefaults resolves it. Nil means "filer". An error skips
	// starting new parts on that pass rather than guessing the wrong SDK.
	BuilderSDK func() (string, error)
	// BuilderModels returns per-SDK default Normal and Hard model overrides
	// from Settings -> Tasks. Nil means built-in defaults only. An error
	// skips starting new parts on that pass rather than guessing models.
	BuilderModels func() (map[string]BuilderModels, error)
	// WindowPriorities returns the windows that have a task priority,
	// window id -> 1 to 9, 1 served first (ByPriority). Nil, or an error,
	// serves every window in queue order.
	WindowPriorities func() (map[string]int, error)
	// Working says whether the session on a pane has background work running
	// (quiet.go). Asked under Lock, so it must answer within seconds; false
	// for "could not ask". Nil means none ever has.
	Working func(paneID string) bool
	Root    string // where worktrees and briefs go
	Now     func() time.Time

	// worked is when each part's background work was last seen running, by
	// the part's id (quiet.go). Guarded by Lock.
	worked map[int64]time.Time

	// parked is the built features waiting on a person's own folder (its
	// trunk has uncommitted changes, say), by id: they hold no slot
	// (SlotsHeld). Guarded by Lock. Empty after a restart, so such a
	// feature holds its slot for the one pass it takes to look again.
	parked map[int64]bool
	// blocks is what holds each parked feature's merge (mergeblock.go).
	blocks blockBook
	// missed is when this daemon first failed to deliver each notice that
	// still waits in the outbox (notices.go), by the notice's id. Guarded by
	// Lock. Empty after a restart, on purpose: the time a notice is tried
	// for counts from the daemon that tries.
	missed map[string]time.Time
	// drainMu makes one drain check at a time (filer.go): a merge's end and
	// a pass both look. marks is each window's drain mark as last read or
	// saved, unmarked the windows read as having none; both under drainMu.
	drainMu  sync.Mutex
	marks    map[string]int64
	unmarked map[string]bool
}

// Rules is what a person may do to a task on this daemon: built work is
// marked merged by hand only where no merge job runs.
func (r *Runner) Rules() Rules { return Rules{HandMerge: r.Jobs == nil} }

// job is one claimed part to start, with its teammates' parts and bus names.
type job struct {
	task       store.Task
	part       store.Part
	mates      []store.Part
	team       []string
	defaultSDK string                   // the builder mode (Runner.BuilderSDK) RunForWithDefaults resolves with
	defaults   map[string]BuilderModels // per-SDK model overrides (Runner.BuilderModels)
}

type builderDefaults struct {
	sdk    string
	models map[string]BuilderModels
}

// Start ticks the runner every `every` for the life of ctx.
func (r *Runner) Start(ctx context.Context, every time.Duration) {
	r.pruneNotices()
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.Tick()
			}
		}
	}()
}

// Tick is one pass: decide under the lock, then start the claimed parts
// without it, and start the job of a feature ready to merge. (A cancel
// closes its task's Claudes itself, at once.)
func (r *Runner) Tick() {
	jobs, mj, changed := r.decide()
	for _, j := range jobs {
		r.start(j)
	}
	if mj != nil {
		r.startMerge(*mj)
	}
	if changed {
		r.Host.TasksChanged()
	}
	r.drainPass()
}

// decide judges every working part, rolls each started task up from its
// parts, picks a feature to merge, and claims what may start. A claimed
// part is saved as running with no pane yet: a daemon that dies mid-start
// leaves a part the next pass fails ("it lost its pane before starting")
// instead of one started twice.
func (r *Runner) decide() ([]job, *mergeJob, bool) {
	r.Lock.Lock()
	defer r.Lock.Unlock()
	tasks, err := r.Store.Tasks()
	if err != nil {
		log.Printf("tasks: list unreadable, runner pass skipped: %v", err)
		return nil, nil, false
	}
	parts, err := r.Store.Parts()
	if err != nil {
		log.Printf("tasks: parts unreadable, runner pass skipped: %v", err)
		return nil, nil, false
	}
	r.forgetParked(tasks)
	untold, told := r.deliverNotices(parts)
	changed := r.watch(parts, untold) || told
	r.publishRoutes(tasks, parts)
	if r.rollup(tasks, parts) {
		changed = true
	}
	// The merge step goes first: the slots are then handed out knowing what
	// this pass put into the merge line and what it parked. Both serve the
	// windows by priority.
	order := r.priorityOrder(tasks)
	mj, picked := r.mergeStep(tasks, parts, order)
	jobs, sent := r.claim(inOrder(tasks, order), parts)
	return jobs, mj, r.blocksMoved() || changed || sent || picked || len(jobs) > 0
}

// mergeStep puts a merge that never got its job back in line and picks the
// next one, unless the merge line is taken: one merge at a time, and its
// tidy-up is part of it. Whether it is taken is the registry's to say (an
// open merge or tidy-up job), not this process's memory, so a daemon that
// just started sees the merge the last one left running. When the jobs
// cannot be read nothing is recovered and nothing picked: "I could not ask"
// is never "none runs". Under the lock.
func (r *Runner) mergeStep(tasks []store.Task, parts []store.Part, order []int) (*mergeJob, bool) {
	if r.Jobs == nil {
		return nil, r.waitForJobs(tasks)
	}
	open, err := r.Jobs.Open(MergeKind, TidyKind)
	if err != nil {
		log.Printf("tasks: the merge jobs were not read, nothing is merged this pass: %v", err)
		return nil, false
	}
	recovered := r.recoverMerges(tasks, open)
	if len(open) > 0 {
		return nil, recovered
	}
	mj, picked := r.pickMerge(tasks, parts, order)
	return mj, recovered || picked
}

// watch judges every working part against its pane, updating parts in
// place. A part in untold is left alone: it was sent back to its worker
// and the worker has not been told yet (notices.go), so its pane still
// shows the turn that ended before the merge, which says nothing about now.
func (r *Runner) watch(parts []store.Part, untold map[int64]bool) bool {
	changed := false
	now := r.Now()
	for i, p := range parts {
		if (p.Status != Running && p.Status != NeedsYou) || untold[p.ID] {
			continue
		}
		st, ok := r.Host.TaskPane(p.PaneID)
		next, moved := Judge(p, st, ok, now)
		if moved && next.Note == noteQuiet {
			next, moved = r.quiet(p, next, st, now)
		}
		if moved && r.savePart(next) {
			parts[i] = next
			changed = true
		}
	}
	return changed
}

// rollup sets each started task's status from its parts.
func (r *Runner) rollup(tasks []store.Task, parts []store.Part) bool {
	changed := false
	for i, t := range tasks {
		if t.Status != Running && t.Status != NeedsYou && t.Status != ReadyToMerge {
			continue
		}
		s := Rollup(PartsOf(parts, t.ID))
		if s == t.Status {
			continue
		}
		t.Status = s
		if s == ReadyToMerge {
			t.FinishedAt = r.Now().UnixMilli()
		}
		if r.saveTask(t) {
			tasks[i] = t
			changed = true
		}
	}
	return changed
}

// claim starts the pending parts of started tasks (a part a worker added, or
// a person retried) and, while its window has a slot free, each next ready
// task with every one of its parts. A started task already at work holds its
// slot, so its new part starts at once; one with nothing at work (every part
// failed or retried) needs a free slot like a new task, and gets it first.
// A built task on its way into the trunk still holds its slot (SlotsHeld),
// so nothing new starts on top of its merge.
// Ahead of both, a failed merge waiting for a slot goes back to its worker
// (claimFixes). It reports whether such a send-back went out.
// tasks come in priority order (ByPriority), so within each of the three
// kinds a window at priority 1 is served before one at 2; the kinds keep
// their order, so a send-back at 2 still goes ahead of a new start at 1.
func (r *Runner) claim(tasks []store.Task, parts []store.Part) ([]job, bool) {
	if r.BuildersOff != "" {
		return nil, r.waitForBuilders(tasks, parts)
	}
	book := r.slotBook(tasks, parts)
	sent := r.claimFixes(tasks, parts, book)
	cfg, ok := r.readBuilderDefaults()
	if !ok {
		return nil, sent
	}
	jobs := r.claimStarted(tasks, parts, book, cfg)
	if book == nil {
		return jobs, sent
	}
	return append(jobs, r.claimNew(tasks, parts, book, cfg)...), sent
}

// readBuilderDefaults reads the queue's builder mode (Runner.BuilderSDK) and
// per-SDK default model overrides (Runner.BuilderModels). False on a read
// error so the pass starts nothing new with guessed settings.
func (r *Runner) readBuilderDefaults() (builderDefaults, bool) {
	var cfg builderDefaults
	if r.BuilderSDK != nil {
		sdk, err := r.BuilderSDK()
		if err != nil {
			log.Printf("tasks: builder sdk unreadable, starting nothing new this pass: %v", err)
			return cfg, false
		}
		cfg.sdk = sdk
	}
	if r.BuilderModels != nil {
		models, err := r.BuilderModels()
		if err != nil {
			log.Printf("tasks: builder models unreadable, starting nothing new this pass: %v", err)
			return cfg, false
		}
		cfg.models = models
	}
	return cfg, true
}

// noteNoBuilders is a waiting task's note on a daemon that starts no
// builders; %s is why.
const noteNoBuilders = "not started: this daemon starts no builders (%s)"

// waitForBuilders says on every task that could start why it does not, on
// a daemon that starts no builders. It reports whether a note changed.
// Under the lock.
func (r *Runner) waitForBuilders(tasks []store.Task, parts []store.Part) bool {
	why := fmt.Sprintf(noteNoBuilders, r.BuildersOff)
	changed := false
	for _, t := range Startable(tasks, parts) {
		if t.Note == why {
			continue
		}
		t.Note = why
		changed = r.saveTask(t) || changed
	}
	return changed
}

// claimStarted starts the pending parts of running and needs-you tasks: at
// once for a task already at work, else only into a free slot (none while
// book is nil, the numbers being unreadable). It counts what it takes.
func (r *Runner) claimStarted(tasks []store.Task, parts []store.Part, book *slotBook, cfg builderDefaults) []job {
	working := Working(parts)
	var jobs []job
	for _, t := range tasks {
		if t.Status != Running && t.Status != NeedsYou {
			continue
		}
		if working[t.ID] {
			jobs = append(jobs, r.claimParts(t, parts, cfg)...)
			continue
		}
		if !book.free(t.WindowID) {
			continue
		}
		if mine := r.claimParts(t, parts, cfg); len(mine) > 0 {
			jobs = append(jobs, mine...)
			book.take(t.WindowID)
		}
	}
	return jobs
}

// claimNew starts each next ready task, with every one of its parts, while
// its window and the daemon have a slot free.
func (r *Runner) claimNew(tasks []store.Task, parts []store.Part, book *slotBook, cfg builderDefaults) []job {
	var jobs []job
	for _, t := range Startable(tasks, parts) {
		if !book.free(t.WindowID) {
			continue
		}
		t.Status, t.Note, t.StartedAt, t.FinishedAt = Running, "", r.Now().UnixMilli(), 0
		if !r.saveTask(t) {
			continue
		}
		jobs = append(jobs, r.claimParts(t, parts, cfg)...)
		book.take(t.WindowID)
	}
	return jobs
}

// claimParts marks a task's pending parts running and returns them as jobs.
func (r *Runner) claimParts(t store.Task, parts []store.Part, cfg builderDefaults) []job {
	mine := PartsOf(parts, t.ID)
	var jobs []job
	for _, p := range mine {
		if p.Status != Pending {
			continue
		}
		p.Status, p.Note, p.PaneID = Running, "", ""
		p.StartedAt, p.FinishedAt = r.Now().UnixMilli(), 0
		if r.savePart(p) {
			mates := matesOf(p, mine)
			jobs = append(jobs, job{task: t, part: p, mates: mates, team: teamOf(t.ID, mates), defaultSDK: cfg.sdk, defaults: cfg.models})
		}
	}
	return jobs
}

// matesOf is the other parts of p's task.
func matesOf(p store.Part, mine []store.Part) []store.Part {
	var out []store.Part
	for _, o := range mine {
		if o.ID != p.ID {
			out = append(out, o)
		}
	}
	return out
}

// teamOf is the bus names of a part's teammates.
func teamOf(taskID int64, mates []store.Part) []string {
	var out []string
	for _, o := range mates {
		out = append(out, BusName(o.RepoPath, taskID))
	}
	return out
}

// start builds a claimed part's worktree and starts its Claude, then saves
// where it runs, or fails the part with the reason.
func (r *Runner) start(j job) {
	l := layoutOf(r.Root, j.task, j.part)
	run := RunForWithDefaults(j.part, j.defaultSDK, j.defaults)
	paneID, err := r.prepareAndStart(j, l, run)
	r.Lock.Lock()
	defer r.Lock.Unlock()
	p := j.part
	if err != nil {
		log.Printf("tasks: #%d part in %s could not start: %v", j.task.ID, p.RepoPath, err)
		r.savePart(finish(p, Failed, "could not start: "+err.Error(), r.Now()))
		return
	}
	if r.cancelled(j.task.ID) {
		// Cancelled while it was starting: the cancel found no pane to close.
		if err := r.Host.ClearTaskFolder(l.worktree); err != nil {
			log.Printf("tasks: #%d was cancelled while starting; its new worker did not close: %v", j.task.ID, err)
		}
		return
	}
	// The start-up grace and the silence limit count from the pane, not
	// the claim: a slow pass of starts must not use up a later part's grace.
	p.PaneID, p.Branch, p.Worktree, p.StartedAt = paneID, l.branch, l.worktree, r.Now().UnixMilli()
	// What it was started with, so a part filed before parts had a model
	// or SDK shows what it actually ran on.
	p.SDK, p.Model, p.Effort = run.SDK, run.Model, run.Effort
	if r.savePart(p) {
		log.Printf("tasks: #%d part started on %s in %s", j.task.ID, l.branch, l.worktree)
	}
}

// cancelled reports whether task id is cancelled now. When that cannot be
// read it answers yes, like a task that is gone: a start that closes its own
// worker shows on the next pass ("it lost its pane before starting"), while
// one that guessed wrong would leave a Claude running on a cancelled task.
func (r *Runner) cancelled(id int64) bool {
	tasks, err := r.Store.Tasks()
	if err != nil {
		log.Printf("tasks: #%d: list unreadable after a start, closing the new worker to be safe: %v", id, err)
		return true
	}
	for _, t := range tasks {
		if t.ID == id {
			return t.Status == Cancelled
		}
	}
	return true // removed
}

func (r *Runner) prepareAndStart(j job, l layout, run Run) (string, error) {
	repo := j.part.RepoPath
	wsID, err := r.Host.TaskWorkspace(repo, j.task.WindowID)
	if err != nil {
		return "", err
	}
	// One Claude per worktree: a past run's worker may still be open there,
	// tracked or not (a start whose pane was never recorded).
	if err := r.Host.ClearTaskFolder(l.worktree); err != nil {
		return "", err
	}
	trunk, err := r.Git.Trunk(repo)
	if err != nil {
		return "", err
	}
	if err := r.Git.AddWorktree(repo, l.worktree, l.branch, trunk); err != nil {
		return "", err
	}
	if err := copyLocalSettings(repo, l.worktree); err != nil {
		return "", err
	}
	servers, err := r.serversBrief(j)
	if err != nil {
		return "", err
	}
	if err := writeBrief(j.task, j.part, l, trunk, j.team, servers); err != nil {
		return "", err
	}
	return r.Host.StartBuilder(builderOf(j, l, run, wsID))
}

func (r *Runner) saveTask(t store.Task) bool {
	t.UpdatedAt = r.Now().UnixMilli()
	if _, err := r.Store.SaveTask(t); err != nil {
		log.Printf("tasks: #%d not saved (%s): %v", t.ID, t.Status, err)
		return false
	}
	return true
}

func (r *Runner) savePart(p store.Part) bool {
	p.UpdatedAt = r.Now().UnixMilli()
	if _, err := r.Store.SavePart(p); err != nil {
		log.Printf("tasks: #%d part in %s not saved (%s): %v", p.TaskID, p.RepoPath, p.Status, err)
		return false
	}
	return true
}
