package threads

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/todos"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "README.md")
	gitRun(t, dir, "commit", "-m", "initial")
}

func TestMigrateThreadsToCoworkers_RealGitDataSafetyAndIdempotency(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hqRepo := filepath.Join(root, "hq")
	beRepo := filepath.Join(root, "backend")
	initGitRepo(t, hqRepo)
	initGitRepo(t, beRepo)

	wtRoot := filepath.Join(root, "worktrees")
	// 1. Clean worktree (0 commits ahead, 0 uncommitted changes) -> removed cleanly.
	wtClean := filepath.Join(wtRoot, "hq", "thread-1")
	gitRun(t, hqRepo, "worktree", "add", "-b", "thread/1-clean", wtClean, "main")

	// 2. Ahead-of-trunk worktree (committed docs, like hq's thread-181) -> MUST BE PRESERVED.
	wtAhead := filepath.Join(wtRoot, "hq", "thread-2")
	gitRun(t, hqRepo, "worktree", "add", "-b", "thread/2-docs", wtAhead, "main")
	docFile := filepath.Join(wtAhead, "plan.md")
	if err := os.WriteFile(docFile, []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, wtAhead, "add", "plan.md")
	gitRun(t, wtAhead, "commit", "-m", "add design doc")

	// 3. Dirty worktree (uncommitted file) + dirty helper worktree -> BOTH MUST BE PRESERVED.
	wtDirty := filepath.Join(wtRoot, "hq", "thread-3")
	gitRun(t, hqRepo, "worktree", "add", "-b", "thread/3-wip", wtDirty, "main")
	dirtyFile := filepath.Join(wtDirty, "notes.md")
	if err := os.WriteFile(dirtyFile, []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtHelperDirty := filepath.Join(wtRoot, "backend", "thread-3")
	gitRun(t, beRepo, "worktree", "add", "-b", "thread/3-wip", wtHelperDirty, "main")
	helperFile := filepath.Join(wtHelperDirty, "draft.txt")
	if err := os.WriteFile(helperFile, []byte("helper work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed threads and sessions.
	thClean, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-clean", Title: "Clean", State: store.ThreadOpen, CreatedAt: 1, UpdatedAt: 1})
	thAhead, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-ahead", Title: "Docs", State: store.ThreadOpen, CreatedAt: 2, UpdatedAt: 2})
	thDirty, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-dirty", Title: "WIP", State: store.ThreadOpen, CreatedAt: 3, UpdatedAt: 3})
	thMerging, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-merging", Title: "Merging", State: store.ThreadMerging, CreatedAt: 4, UpdatedAt: 4})

	leftHistory := []store.LeftConversation{{ID: "conv-prev", At: 10, Key: "k", SDK: store.SDKAntigravity}}
	for _, sess := range []store.RunnerSession{
		{
			ID: "lead-clean", Name: "hq-thread-1", Cwd: wtClean, Wanted: store.SessionRunning,
			PaneID: "p-clean", WorkspaceID: "ws-hq", Title: "Clean", ThreadID: thClean.ID, Role: store.RoleLead,
			Repo: hqRepo, Worktree: wtClean, Branch: "thread/1-clean", Conversation: "conv-clean", Left: leftHistory, SDK: store.SDKAntigravity, CreatedAt: 1,
		},
		{
			ID: "lead-ahead", Name: "hq-thread-2", Cwd: wtAhead, Wanted: store.SessionAsleep,
			PaneID: "p-ahead", WorkspaceID: "ws-hq", Title: "Docs", ThreadID: thAhead.ID, Role: store.RoleLead,
			Repo: hqRepo, Worktree: wtAhead, Branch: "thread/2-docs", Conversation: "conv-ahead", SDK: store.SDKAntigravity, CreatedAt: 2,
		},
		{
			ID: "lead-dirty", Name: "hq-thread-3", Cwd: wtDirty, Wanted: store.SessionRunning,
			PaneID: "p-dirty", WorkspaceID: "ws-hq", Title: "WIP", ThreadID: thDirty.ID, Role: store.RoleLead,
			Repo: hqRepo, Worktree: wtDirty, Branch: "thread/3-wip", SDK: store.SDKClaude, CreatedAt: 3,
		},
		{
			ID: "helper-dirty", Name: "backend-thread-3", Cwd: wtHelperDirty, Wanted: store.SessionRunning,
			PaneID: "p-help", WorkspaceID: "ws-backend", Title: "WIP", ThreadID: thDirty.ID, Role: store.RoleHelper,
			Repo: beRepo, Worktree: wtHelperDirty, Branch: "thread/3-wip", CreatedAt: 4,
		},
		{
			ID: "lead-merging", Name: "hq-thread-4", Cwd: hqRepo, Wanted: store.SessionRunning,
			PaneID: "p-merge", WorkspaceID: "ws-hq", Title: "Merging", ThreadID: thMerging.ID, Role: store.RoleLead,
			Repo: hqRepo, ReadOnly: true, CreatedAt: 5,
		},
	} {
		if err := st.AddRunnerSession(sess); err != nil {
			t.Fatalf("add %s: %v", sess.ID, err)
		}
	}

	host := &fakeHost{window: "w1", list: []*model.Workspace{
		{ID: "ws-hq", Name: "hq", RepoPath: hqRepo},
		{ID: "ws-backend", Name: "backend", RepoPath: beRepo},
	}}
	sess := &fakeSessions{st: st}
	execGit := taskq.ExecGit{}
	svc := &Service{
		St: st, Sessions: sess, Host: host,
		Lander: taskq.Lander{Git: execGit, MergeGit: execGit, Tag: "threads"},
		Root:   wtRoot, Now: func() time.Time { return time.UnixMilli(5000) },
	}
	book := &todos.Book{Store: st}
	var synced []string
	hooks := MigrateHooks{
		AddTodoOnce: func(repo, prefix, text, urgency, by string) (bool, error) {
			_, added, err := book.AddOnce(repo, prefix, text, urgency, by)
			return added, err
		},
		SyncSession: func(s store.RunnerSession) { synced = append(synced, s.ID+":"+s.Name) },
	}

	svc.MigrateThreadsToCoworkers(hooks)

	// 1. Clean worktree was removed; lead-clean upgraded with preserved conversation & history.
	if _, err := os.Stat(wtClean); !os.IsNotExist(err) {
		t.Fatalf("clean 0-commit worktree should have been removed: %v", err)
	}
	gotClean, _ := st.RunnerSession("lead-clean")
	if gotClean.Kind != store.SessionCoworker || gotClean.Name != "hq-agy" || gotClean.Cwd != hqRepo ||
		gotClean.ThreadID != 0 || gotClean.Role != "" || gotClean.Worktree != "" || gotClean.Branch != "" || gotClean.ReadOnly ||
		gotClean.Conversation != "conv-clean" || len(gotClean.Left) != 1 || gotClean.Left[0].ID != "conv-prev" {
		t.Fatalf("lead-clean after migration: %+v", gotClean)
	}

	// 2. Ahead worktree MUST still exist untouched on disk, and filed a medium to-do on hq.
	if _, err := os.Stat(docFile); err != nil {
		t.Fatalf("ahead worktree file MUST be preserved: %v", err)
	}
	gotAhead, _ := st.RunnerSession("lead-ahead")
	if gotAhead.Kind != store.SessionCoworker || gotAhead.Name != "hq-agy-2" || gotAhead.Cwd != hqRepo || gotAhead.Conversation != "conv-ahead" {
		t.Fatalf("lead-ahead after migration: %+v", gotAhead)
	}

	// 3. Dirty lead worktree AND dirty helper worktree MUST still exist untouched; helper ended.
	if _, err := os.Stat(dirtyFile); err != nil {
		t.Fatalf("dirty lead worktree file MUST be preserved: %v", err)
	}
	if _, err := os.Stat(helperFile); err != nil {
		t.Fatalf("dirty helper worktree file MUST be preserved: %v", err)
	}
	gotDirty, _ := st.RunnerSession("lead-dirty")
	if gotDirty.Kind != store.SessionCoworker || gotDirty.Name != "hq-claude" || gotDirty.Cwd != hqRepo {
		t.Fatalf("lead-dirty after migration: %+v", gotDirty)
	}
	gotHelper, _ := st.RunnerSession("helper-dirty")
	if gotHelper.Wanted != store.SessionDone {
		t.Fatalf("helper should be stood down: %+v", gotHelper)
	}

	// 4. Merging thread was untouched.
	gotMerging, _ := st.RunnerSession("lead-merging")
	if gotMerging.ThreadID != thMerging.ID || gotMerging.Kind == store.SessionCoworker {
		t.Fatalf("merging thread must not be migrated: %+v", gotMerging)
	}

	// 5. Old threads marked ended.
	for _, id := range []int64{thClean.ID, thAhead.ID, thDirty.ID} {
		th, _ := st.Thread(id)
		if th.State != store.ThreadEnded {
			t.Fatalf("thread #%d state = %q, want ended", id, th.State)
		}
	}

	// 6. To-dos filed on hq (2: ahead + dirty) and backend (1: dirty helper), all medium by ccmux.
	hqTodos, _ := book.List(hqRepo)
	if len(hqTodos) != 2 {
		t.Fatalf("hq todos: got %d (%+v), want 2", len(hqTodos), hqTodos)
	}
	for _, td := range hqTodos {
		if td.Urgency != "medium" || td.AddedBy != "ccmux" || !strings.Contains(td.Text, "Preserved thread #") {
			t.Fatalf("unexpected hq todo: %+v", td)
		}
	}
	beTodos, _ := book.List(beRepo)
	if len(beTodos) != 1 || !strings.Contains(beTodos[0].Text, wtHelperDirty) {
		t.Fatalf("backend todos: %+v", beTodos)
	}

	// 7. Running converted sessions (lead-clean, lead-dirty) queued for RestartBetweenTurns; asleep (lead-ahead) not.
	if len(sess.restarted) != 2 || sess.restarted[0] != "lead-clean" || sess.restarted[1] != "lead-dirty" {
		t.Fatalf("restarted between turns: %v", sess.restarted)
	}
	if len(synced) != 3 {
		t.Fatalf("synced sessions: %v", synced)
	}

	// 8. Converted coworkers are immediately indexed for side helpers.
	if route, ok := svc.Route(gotClean.PaneID, "backend"); !ok || route.Name != "backend-for-hq-agy" {
		t.Fatalf("migrated coworker side helper route: %+v %v", route, ok)
	}

	// 9. Idempotency: running migration a second time does nothing.
	synced = nil
	sess.restarted = nil
	svc.MigrateThreadsToCoworkers(hooks)
	if len(synced) != 0 || len(sess.restarted) != 0 {
		t.Fatalf("second migration run should be a no-op: synced=%v restarted=%v", synced, sess.restarted)
	}
	if after, _ := book.List(hqRepo); len(after) != 2 {
		t.Fatalf("no duplicate todos on second run: %+v", after)
	}
}

// With walls on (or their setting unreadable) no thread is converted: a
// co-worker runs unwalled in the repo's main folder, so the conversion
// would carry a walled lead's conversation out of its walls.
func TestMigrateThreadsToCoworkers_LeavesThreadsAloneWhileWallsMayBeOn(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo := filepath.Join(root, "hq")
	wt := filepath.Join(root, "worktrees", "hq", "thread-1")
	th, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead", Title: "T", State: store.ThreadOpen, CreatedAt: 1, UpdatedAt: 1})
	if err := st.AddRunnerSession(store.RunnerSession{
		ID: "lead", Name: "hq-thread-1", Cwd: wt, Wanted: store.SessionRunning, PaneID: "p1",
		WorkspaceID: "ws-hq", ThreadID: th.ID, Role: store.RoleLead, Repo: repo, Worktree: wt, CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		St: st, Sessions: &fakeSessions{st: st},
		Host: &fakeHost{window: "w1", list: []*model.Workspace{{ID: "ws-hq", Name: "hq", RepoPath: repo}}},
		Now:  func() time.Time { return time.UnixMilli(5000) },
	}
	asked := 0
	svc.MigrateThreadsToCoworkers(MigrateHooks{WallsMayBeOn: func() bool { asked++; return true }})

	if asked != 1 {
		t.Fatalf("walls asked %d times, want 1", asked)
	}
	got, _ := st.RunnerSession("lead")
	if got.Role != store.RoleLead || got.Worktree != wt || got.Cwd != wt || got.ThreadID != th.ID {
		t.Fatalf("a lead was converted while walls may be on: %+v", got)
	}
	open, _ := st.OpenUserThreads()
	if len(open) != 1 {
		t.Fatalf("open threads = %d, want 1 left as it was", len(open))
	}
	if v, err := st.GetSetting(coworkerMigrationDoneKey); err != nil || v != "" {
		t.Fatalf("done-mark must not be set when walls blocked migration: got %q err=%v", v, err)
	}

	// Once walls are off, migration runs and sets the done-mark.
	svc.MigrateThreadsToCoworkers(MigrateHooks{WallsMayBeOn: func() bool { return false }})
	got, _ = st.RunnerSession("lead")
	if got.Kind != store.SessionCoworker || got.ThreadID != 0 {
		t.Fatalf("lead should be migrated once walls allow: %+v", got)
	}
	if v, err := st.GetSetting(coworkerMigrationDoneKey); err != nil || v != "1" {
		t.Fatalf("done-mark should be set after migration: got %q err=%v", v, err)
	}
}

// A thread created after the one-time migration has completed must NOT be
// converted on subsequent daemon startups.
func TestMigrateThreadsToCoworkers_DoneMarkSkipsLaterThreads(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo := filepath.Join(root, "hq")
	initGitRepo(t, repo)

	svc := &Service{
		St: st, Sessions: &fakeSessions{st: st},
		Host:   &fakeHost{window: "w1", list: []*model.Workspace{{ID: "ws-hq", Name: "hq", RepoPath: repo}}},
		Lander: taskq.Lander{Git: taskq.ExecGit{}, MergeGit: taskq.ExecGit{}, Tag: "threads"},
		Now:    func() time.Time { return time.UnixMilli(5000) },
	}

	// First startup with no open threads marks migration done.
	svc.MigrateThreadsToCoworkers(MigrateHooks{})
	if v, err := st.GetSetting(coworkerMigrationDoneKey); err != nil || v != "1" {
		t.Fatalf("done-mark after clean startup: got %q err=%v", v, err)
	}

	// A new user thread is created later.
	th, err := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-new", Title: "Later", State: store.ThreadOpen, CreatedAt: 10, UpdatedAt: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRunnerSession(store.RunnerSession{
		ID: "lead-new", Name: "hq-thread-new", Cwd: repo, Wanted: store.SessionRunning, PaneID: "p-new",
		WorkspaceID: "ws-hq", ThreadID: th.ID, Role: store.RoleLead, Repo: repo, CreatedAt: 10,
	}); err != nil {
		t.Fatal(err)
	}

	// Second startup skips migration immediately; the new thread stays untouched.
	var synced []string
	svc.MigrateThreadsToCoworkers(MigrateHooks{
		SyncSession: func(s store.RunnerSession) { synced = append(synced, s.ID) },
	})
	if len(synced) != 0 {
		t.Fatalf("second startup should skip migration, synced=%v", synced)
	}
	got, _ := st.RunnerSession("lead-new")
	if got.Kind == store.SessionCoworker || got.ThreadID != th.ID {
		t.Fatalf("thread created after done-mark must not be converted: %+v", got)
	}
}

type failConvertStore struct {
	*store.SQLite
	err error
}

func (f failConvertStore) ConvertThreadToCoworker(string, string, string, int64) error {
	return f.err
}

// If ConvertThreadToCoworker fails, a clean worktree must NOT be deleted on
// disk and the done-mark must NOT be set.
func TestMigrateThreadsToCoworkers_ConvertFailureKeepsWorktree(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo := filepath.Join(root, "hq")
	initGitRepo(t, repo)
	wt := filepath.Join(root, "worktrees", "hq", "thread-1")
	gitRun(t, repo, "worktree", "add", "-b", "thread/1-clean", wt, "main")

	th, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-1", Title: "Clean", State: store.ThreadOpen, CreatedAt: 1, UpdatedAt: 1})
	if err := st.AddRunnerSession(store.RunnerSession{
		ID: "lead-1", Name: "hq-thread-1", Cwd: wt, Wanted: store.SessionRunning, PaneID: "p1",
		WorkspaceID: "ws-hq", ThreadID: th.ID, Role: store.RoleLead, Repo: repo, Worktree: wt, Branch: "thread/1-clean", CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}

	execGit := taskq.ExecGit{}
	svc := &Service{
		St:       failConvertStore{SQLite: st, err: errors.New("db locked")},
		Sessions: &fakeSessions{st: st},
		Host:     &fakeHost{window: "w1", list: []*model.Workspace{{ID: "ws-hq", Name: "hq", RepoPath: repo}}},
		Lander:   taskq.Lander{Git: execGit, MergeGit: execGit, Tag: "threads"},
		Now:      func() time.Time { return time.UnixMilli(5000) },
	}
	svc.MigrateThreadsToCoworkers(MigrateHooks{})

	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("clean worktree must remain on disk when ConvertThreadToCoworker fails: %v", err)
	}
	if v, err := st.GetSetting(coworkerMigrationDoneKey); err != nil || v != "" {
		t.Fatalf("done-mark must not be set when a thread failed to convert: got %q err=%v", v, err)
	}
}

type failReadStore struct {
	*store.SQLite
	failSessions bool
	failLead     bool
	failSave     bool
}

func (f failReadStore) RunnerSessions() ([]store.RunnerSession, error) {
	if f.failSessions {
		return nil, errors.New("sessions locked")
	}
	return f.SQLite.RunnerSessions()
}

func (f failReadStore) RunnerSession(id string) (*store.RunnerSession, error) {
	if f.failLead {
		return nil, errors.New("lead locked")
	}
	return f.SQLite.RunnerSession(id)
}

func (f failReadStore) SaveThread(th store.Thread) error {
	if f.failSave {
		return errors.New("save thread locked")
	}
	return f.SQLite.SaveThread(th)
}

func TestMigrateThreadsToCoworkers_TransientDBErrorsDoNotSealDoneMark(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failSessions bool
		failLead     bool
		failSave     bool
	}{
		{"RunnerSessions error", true, false, false},
		{"RunnerSession lead error", false, true, false},
		{"SaveThread error", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			st, err := store.Open(filepath.Join(root, "reg.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			repo := filepath.Join(root, "hq")
			initGitRepo(t, repo)
			th, _ := st.AddThread(store.Thread{Group: "w1", LeadSession: "lead-1", Title: "Open", State: store.ThreadOpen, CreatedAt: 1, UpdatedAt: 1})
			if err := st.AddRunnerSession(store.RunnerSession{
				ID: "lead-1", Name: "hq-thread-1", Cwd: repo, Wanted: store.SessionRunning, PaneID: "p1",
				WorkspaceID: "ws-hq", ThreadID: th.ID, Role: store.RoleLead, Repo: repo, CreatedAt: 1,
			}); err != nil {
				t.Fatal(err)
			}
			execGit := taskq.ExecGit{}
			svc := &Service{
				St:       failReadStore{SQLite: st, failSessions: tc.failSessions, failLead: tc.failLead, failSave: tc.failSave},
				Sessions: &fakeSessions{st: st},
				Host:     &fakeHost{window: "w1", list: []*model.Workspace{{ID: "ws-hq", Name: "hq", RepoPath: repo}}},
				Lander:   taskq.Lander{Git: execGit, MergeGit: execGit, Tag: "threads"},
				Now:      func() time.Time { return time.UnixMilli(5000) },
			}
			svc.MigrateThreadsToCoworkers(MigrateHooks{})
			if v, err := st.GetSetting(coworkerMigrationDoneKey); err != nil || v != "" {
				t.Fatalf("%s: done-mark must stay empty so next startup retries, got %q err=%v", tc.name, v, err)
			}
		})
	}
}
