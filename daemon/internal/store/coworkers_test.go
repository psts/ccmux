package store

import (
	"path/filepath"
	"testing"
)

func TestRepoCoworkersAndSideLeads(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rows := []RunnerSession{
		{ID: "lead1", Cwd: "/r/app", Wanted: SessionRunning, WorkspaceID: "ws-app", PaneID: "p1", Kind: SessionLead, CreatedAt: 1},
		{ID: "cw1", Name: "app-agy", Cwd: "/r/app", Wanted: SessionRunning, WorkspaceID: "ws-app", PaneID: "p2", Kind: SessionCoworker, SDK: SDKAntigravity, CreatedAt: 2},
		{ID: "cw2", Name: "app-claude", Cwd: "/r/app", Wanted: SessionAsleep, WorkspaceID: "ws-app", PaneID: "p3", Kind: SessionCoworker, CreatedAt: 3},
		{ID: "cw-done", Name: "app-old", Cwd: "/r/app", Wanted: SessionDone, WorkspaceID: "ws-app", PaneID: "p4", Kind: SessionCoworker, CreatedAt: 4},
		{ID: "planner", Cwd: "/r/app", Wanted: SessionRunning, WorkspaceID: "ws-app", PaneID: "p5", Kind: SessionPlanner, CreatedAt: 5},
		{ID: "member", Cwd: "/r/app", Wanted: SessionRunning, WorkspaceID: "ws-app", PaneID: "p6", Kind: SessionCoworker, ThreadID: 9, CreatedAt: 6},
		{ID: "other-ws", Name: "be-agy", Cwd: "/r/be", Wanted: SessionRunning, WorkspaceID: "ws-be", PaneID: "p7", Kind: SessionCoworker, CreatedAt: 7},
	}
	for _, r := range rows {
		if err := st.AddRunnerSession(r); err != nil {
			t.Fatalf("add %s: %v", r.ID, err)
		}
	}

	got, err := st.RepoCoworkers("ws-app")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lead1", "cw1", "cw2"}
	if len(got) != len(want) {
		t.Fatalf("RepoCoworkers: got %d (%+v), want %v", len(got), got, want)
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("RepoCoworkers[%d] = %s, want %s", i, got[i].ID, id)
		}
	}

	leads, err := st.SideLeads()
	if err != nil {
		t.Fatal(err)
	}
	wantLeads := []string{"lead1", "cw1", "cw2", "planner", "other-ws"}
	if len(leads) != len(wantLeads) {
		t.Fatalf("SideLeads: got %d, want %v", len(leads), wantLeads)
	}
	for i, id := range wantLeads {
		if leads[i].ID != id {
			t.Fatalf("SideLeads[%d] = %s, want %s", i, leads[i].ID, id)
		}
	}
}

func TestConvertThreadToCoworkerAndOpenUserThreads(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	thOpen, err := st.AddThread(Thread{Group: "w1", LeadSession: "s-open", Title: "Design", State: ThreadOpen, CreatedAt: 1, UpdatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	thMerging, _ := st.AddThread(Thread{Group: "w1", LeadSession: "s-merging", State: ThreadMerging, CreatedAt: 2, UpdatedAt: 2})
	thSide, _ := st.AddThread(Thread{Group: "w1", LeadSession: "s-lead", Kind: ThreadSide, State: ThreadOpen, CreatedAt: 3, UpdatedAt: 3})
	thTask, _ := st.AddThread(Thread{Group: "w1", LeadSession: "", TaskID: 42, State: ThreadOpen, CreatedAt: 4, UpdatedAt: 4})
	thEndedLead, _ := st.AddThread(Thread{Group: "w1", LeadSession: "s-done", State: ThreadOpen, CreatedAt: 5, UpdatedAt: 5})
	_ = thMerging
	_ = thSide
	_ = thTask
	_ = thEndedLead

	left := []LeftConversation{{ID: "conv-old", At: 50, Key: "k1", SDK: SDKAntigravity}}
	for _, s := range []RunnerSession{
		{
			ID: "s-open", Name: "hq-thread-1", Cwd: "/wt/hq/thread-1", Model: "pro", Wanted: SessionRunning,
			PaneID: "p-open", WorkspaceID: "ws-hq", Title: "Design", ThreadID: thOpen.ID, Role: RoleLead,
			Repo: "/r/hq", Worktree: "/wt/hq/thread-1", Branch: "thread/1-design", ReadOnly: true,
			Conversation: "conv-live", Left: left, SDK: SDKAntigravity, CreatedAt: 1, UpdatedAt: 1,
		},
		{ID: "s-merging", Cwd: "/r/hq", Wanted: SessionRunning, PaneID: "p-m", WorkspaceID: "ws-hq", ThreadID: thMerging.ID, Role: RoleLead},
		{ID: "s-lead", Cwd: "/r/hq", Wanted: SessionRunning, PaneID: "p-l", WorkspaceID: "ws-hq", Kind: SessionLead},
		{ID: "s-done", Cwd: "/r/hq", Wanted: SessionDone, PaneID: "p-d", WorkspaceID: "ws-hq", ThreadID: thEndedLead.ID, Role: RoleLead},
	} {
		if err := st.AddRunnerSession(s); err != nil {
			t.Fatalf("add %s: %v", s.ID, err)
		}
	}

	open, err := st.OpenUserThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != thOpen.ID {
		t.Fatalf("OpenUserThreads: got %+v, want only #%d", open, thOpen.ID)
	}

	if err := st.ConvertThreadToCoworker("s-open", "hq-agy", "/r/hq", 999); err != nil {
		t.Fatal(err)
	}
	got, err := st.RunnerSession("s-open")
	if err != nil || got == nil {
		t.Fatalf("read converted: %+v %v", got, err)
	}
	if got.Kind != SessionCoworker || got.Name != "hq-agy" || got.Cwd != "/r/hq" ||
		got.ThreadID != 0 || got.Role != "" || got.Repo != "" || got.Worktree != "" || got.Branch != "" || got.ReadOnly {
		t.Fatalf("converted fields wrong: %+v", got)
	}
	if got.Conversation != "conv-live" || len(got.Left) != 1 || got.Left[0].ID != "conv-old" ||
		got.SDK != SDKAntigravity || got.Model != "pro" || got.Title != "Design" || got.PaneID != "p-open" || got.WorkspaceID != "ws-hq" {
		t.Fatalf("preserved fields changed: %+v", got)
	}
}
