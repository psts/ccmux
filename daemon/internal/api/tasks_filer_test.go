package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/store"
)

// A task's FiledBy is its filer's workspace name and its WindowID the
// window's id; the bus knows neither. Without a FilerPane (a planner's task
// or an older one) the host turns them into the repo's folder name in the
// window's group, reaching the repo's main session.
func TestTaskHost_TellFilerReachesTheReposSessionByItsFolderName(t *testing.T) {
	f := newWindowAgentFixture(t, "sleep 1;:")
	f.srv.EnablePeers(peers.NewService(f.st, f.srv.mgr, testSecret))
	peer, _ := registerOnPane(t, f, f.ws.Panes[0].ID, "/tmp")
	h := taskHost{mgr: f.srv.mgr, peers: f.srv.peersSvc}
	for i := 0; i < 2; i++ {
		if err := h.TellFiler(f.winID, "flood", "", "queue-drained-x-1-flood", "the queue is empty", false); err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := f.srv.peersSvc.Poll(peer)
	if len(evs) != 1 || evs[0].FromName != "claude-peers" || !strings.Contains(evs[0].Text, "the queue is empty") {
		t.Fatalf("the repo's session heard %+v, want the one message from the bus", evs)
	}
	for i := 0; i < 2; i++ {
		if err := h.TellFiler(f.winID, "flood", "", "task-landed-1", "Task #1 merged", true); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := f.st.PendingNotices(peer); err != nil || len(pending) != 1 {
		t.Fatalf("quiet notices waiting = %v %v, want one", pending, err)
	}
	if err := h.TellFiler(f.winID, "nobody", "", "", "hi", false); err == nil {
		t.Fatal("a filer with no workspace in the window was reported told")
	}
	if err := h.TellFiler("no-such-window", "flood", "", "", "hi", false); err == nil {
		t.Fatal("a window with no name was reported told")
	}
	if err := (taskHost{mgr: f.srv.mgr}).TellFiler(f.winID, "flood", "", "", "hi", false); err == nil {
		t.Fatal("a daemon with no bus reported a filer told")
	}
}

// When a task carries FilerPane (a thread or Antigravity session that filed
// it), both quiet landed notices and waking drain messages go to that exact
// session, not the repo's main session. Once that session has gone, it falls
// back to the repo's main session.
func TestTaskHost_TellFilerReachesFilingPaneAndFallsBackWhenGone(t *testing.T) {
	f := newWindowAgentFixture(t, "sleep 1;:")
	f.srv.EnablePeers(peers.NewService(f.st, f.srv.mgr, testSecret))
	mainPeer, _ := registerOnPane(t, f, f.ws.Panes[0].ID, "/tmp")
	threadPane := "pane-thread-agy"
	threadPeer := f.srv.peersSvc.Register(peers.RegisterReq{Name: "tmp-thread-117", CWD: "/tmp", PaneID: threadPane}).PeerID
	h := taskHost{mgr: f.srv.mgr, peers: f.srv.peersSvc}

	if err := h.TellFiler(f.winID, "flood", threadPane, "task-landed-293", "Task #293 merged", true); err != nil {
		t.Fatal(err)
	}
	if err := h.TellFiler(f.winID, "flood", threadPane, "queue-drained-w-293-flood-"+threadPane, "queue empty", false); err != nil {
		t.Fatal(err)
	}
	if evs, _ := f.srv.peersSvc.Poll(threadPeer); len(evs) != 1 || !strings.Contains(evs[0].Text, "queue empty") || !strings.Contains(evs[0].Text, "Task #293 merged") {
		t.Fatalf("filing thread heard %+v, want drain + folded landed notice", evs)
	}
	if evs, _ := f.srv.peersSvc.Poll(mainPeer); len(evs) != 0 {
		t.Fatalf("main session should not hear tasks filed by the thread: %+v", evs)
	}
	if pending, _ := f.st.PendingNotices(mainPeer); len(pending) != 0 {
		t.Fatalf("main session should have no quiet notices: %+v", pending)
	}

	// If the filing pane has closed, TellFiler falls back to the repo's main session.
	if err := h.TellFiler(f.winID, "flood", "pane-closed-thread", "queue-drained-w-294-flood-pane-closed-thread", "fallback drain", false); err != nil {
		t.Fatal(err)
	}
	if evs, _ := f.srv.peersSvc.Poll(mainPeer); len(evs) != 1 || !strings.Contains(evs[0].Text, "fallback drain") {
		t.Fatalf("main session fallback heard %+v, want fallback drain", evs)
	}
}

// Filing from a thread/main pane stamps FilerPane; filing from a repo planner
// leaves FilerPane empty so its tasks still report to the repo's main session.
func TestTasks_FilingStampsFilerPaneExceptForPlanners(t *testing.T) {
	s := taskServer(t)
	repoDir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := s.mgr.CreateAgentHome("app", "tester", "w1", "", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.SeedWindowMembership(ws.ID, "w1"); err != nil {
		t.Fatal(err)
	}
	s.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-thread", PaneID: "pane-thread", WorkspaceID: ws.ID, Name: "app-thread-1", Cwd: repoDir, Wanted: store.SessionRunning, SDK: store.SDKAntigravity})
	s.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-plan", PaneID: "pane-plan", WorkspaceID: ws.ID, Kind: store.SessionPlanner, Name: "app-planner", Cwd: repoDir, Wanted: store.SessionRunning})

	call(t, s, taskFiler{repo: repoDir, session: "app", pane: "pane-thread", window: "w1"}, paneTaskReq{Action: "file", Title: "from thread", Plan: "p"})
	call(t, s, taskFiler{repo: repoDir, session: "app", pane: "pane-plan", window: "w1"}, paneTaskReq{Action: "file", Title: "from planner", Plan: "p"})

	t1, _ := s.tasks.Task(1)
	t2, _ := s.tasks.Task(2)
	if t1.FilerPane != "pane-thread" {
		t.Fatalf("thread-filed task FilerPane = %q, want pane-thread", t1.FilerPane)
	}
	if t2.FilerPane != "" {
		t.Fatalf("planner-filed task FilerPane = %q, want empty", t2.FilerPane)
	}
}
