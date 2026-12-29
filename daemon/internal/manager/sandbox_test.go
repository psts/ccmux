package manager

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

func TestManager_WrapPaneCommandRules(t *testing.T) {
	var seen []string
	m := &Manager{
		PaneSandbox: func(ws *model.Workspace, p *model.Pane, cmd string) (string, error) {
			seen = append(seen, p.ID+":"+p.Harness)
			return "WRAPPED[" + cmd + "]", nil
		},
	}
	ws := &model.Workspace{ID: "w1", RepoPath: "/repo"}

	// Harness panes wrap.
	got, didWrap, err := m.wrapPaneCommand(ws, &model.Pane{ID: "p1", Harness: "opencode"}, "opencode")
	if err != nil || !didWrap || got != "WRAPPED[opencode]" {
		t.Fatalf("opencode wrap = (%q, %v, %v)", got, didWrap, err)
	}
	got, didWrap, err = m.wrapPaneCommand(ws, &model.Pane{ID: "p2", Harness: "codex"}, "codex")
	if err != nil || !didWrap || got != "WRAPPED[codex]" {
		t.Fatalf("codex wrap = (%q, %v, %v)", got, didWrap, err)
	}

	// Plain shells, empty commands, and role agents stay open.
	if got, didWrap, err := m.wrapPaneCommand(ws, &model.Pane{ID: "p3"}, "vim"); err != nil || didWrap || got != "vim" {
		t.Fatalf("plain shell should not wrap: (%q, %v, %v)", got, didWrap, err)
	}
	if got, didWrap, err := m.wrapPaneCommand(ws, &model.Pane{ID: "p4", Harness: "opencode"}, ""); err != nil || didWrap || got != "" {
		t.Fatalf("empty cmd should not wrap: (%q, %v, %v)", got, didWrap, err)
	}
	if got, didWrap, err := m.wrapPaneCommand(&model.Workspace{ID: "wa", Agent: "radar"}, &model.Pane{ID: "p5", Harness: "opencode"}, "opencode"); err != nil || didWrap || got != "opencode" {
		t.Fatalf("agent workspace must not wrap: (%q, %v, %v)", got, didWrap, err)
	}
	if got, didWrap, err := m.wrapPaneCommand(ws, &model.Pane{ID: "p6", Harness: "opencode", Agent: "radar"}, "opencode"); err != nil || didWrap || got != "opencode" {
		t.Fatalf("agent pane must not wrap: (%q, %v, %v)", got, didWrap, err)
	}
	if !slices.Equal(seen, []string{"p1:opencode", "p2:codex"}) {
		t.Fatalf("unexpected wrapped panes: %v", seen)
	}

	// Fail closed on wrap error and clean up earlier panes during revive (keeping ownDir).
	type cleanupCall struct {
		paneID    string
		permanent bool
	}
	var cleaned []cleanupCall
	m.CleanupPaneSandbox = func(paneID string, permanent bool) {
		cleaned = append(cleaned, cleanupCall{paneID: paneID, permanent: permanent})
	}
	m.PaneSandbox = func(ws *model.Workspace, p *model.Pane, cmd string) (string, error) {
		if p.ID == "p-bad" {
			return "", errors.New("srt not ready")
		}
		return "WRAPPED[" + cmd + "]", nil
	}
	ws.Panes = []*model.Pane{
		{ID: "p-ok", Harness: "opencode", StartupCommand: "opencode"},
		{ID: "p-bad", Harness: "codex", StartupCommand: "codex"},
	}
	if _, _, err := m.wrapReviveCommands(ws, nil); err == nil || !strings.Contains(err.Error(), "srt not ready") {
		t.Fatalf("wrapReviveCommands must fail closed: %v", err)
	}
	if !slices.Equal(cleaned, []cleanupCall{{paneID: "p-ok", permanent: false}}) {
		t.Fatalf("failed revive must non-permanently clean up earlier wrapped panes: %v", cleaned)
	}
}

func TestManager_TmuxHarnessSandboxWrapFailClosedAndCleanup(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	const socket = "ccmux-sandbox-wrap-itest"
	tsrv := &tmux.Server{Socket: socket, ConfigPath: "../../config/tmux.conf"}
	_ = tsrv.KillServer()
	t.Cleanup(func() { _ = tsrv.KillServer() })

	st, err := store.Open(t.TempDir() + "/reg.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := New(ctx, tsrv, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}

	type cleanupCall struct {
		paneID    string
		permanent bool
	}
	var mu sync.Mutex
	var wrappedCalls []string
	var cleaned []cleanupCall
	failSandbox := false
	mgr.PaneSandbox = func(ws *model.Workspace, p *model.Pane, cmd string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if failSandbox {
			return "", errors.New("host lacks srt")
		}
		wrappedCalls = append(wrappedCalls, p.Harness+":"+cmd)
		return "printf 'SANDBOXED_" + strings.ToUpper(p.Harness) + "_OK'", nil
	}
	mgr.CleanupPaneSandbox = func(paneID string, permanent bool) {
		mu.Lock()
		defer mu.Unlock()
		cleaned = append(cleaned, cleanupCall{paneID: paneID, permanent: permanent})
	}

	ws, err := mgr.CreateWorkspace("demo", "/tmp", "/tmp", "", "tester", "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. SpawnHarnessPane wraps delivered command while persisting raw h.Command.
	oc := harness.Harness{Name: "opencode", Command: "opencode"}
	pOC, err := mgr.SpawnHarnessPane(ws.ID, "/tmp", "tester", oc, "")
	if err != nil {
		t.Fatalf("SpawnHarnessPane opencode: %v", err)
	}
	if pOC.StartupCommand != "opencode" {
		t.Fatalf("StartupCommand persisted wrapped command: %q", pOC.StartupCommand)
	}
	ctrl := mgr.Controller(ws.ID)
	deadline := time.Now().Add(4 * time.Second)
	for {
		out, _ := ctrl.CaptureText(pOC.ID)
		if strings.Contains(string(out), "SANDBOXED_OPENCODE_OK") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("opencode pane did not run wrapped command; screen:\n%s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 2. Fail closed when host lacks srt: no new pane added.
	failSandbox = true
	beforeCount := len(mgr.Workspace(ws.ID).Panes)
	if _, err := mgr.SpawnHarnessPane(ws.ID, "/tmp", "tester", harness.Harness{Name: "codex", Command: "codex"}, ""); err == nil || !strings.Contains(err.Error(), "host lacks srt") {
		t.Fatalf("expected fail-closed error, got: %v", err)
	}
	if got := len(mgr.Workspace(ws.ID).Panes); got != beforeCount {
		t.Fatalf("failed spawn added pane: %d -> %d", beforeCount, got)
	}

	// 3. KillPane permanently cleans up sandbox files (including ownDir) for the dropped pane.
	if err := mgr.KillPane(ws.ID, pOC.ID); err != nil {
		t.Fatalf("KillPane: %v", err)
	}
	mu.Lock()
	gotCleaned := append([]cleanupCall(nil), cleaned...)
	mu.Unlock()
	if !slices.Contains(gotCleaned, cleanupCall{paneID: pOC.ID, permanent: true}) {
		t.Fatalf("KillPane did not invoke permanent CleanupPaneSandbox for %s: %v", pOC.ID, gotCleaned)
	}

	// 4. Archive keeps ownDir (permanent=false) + Revive fails closed while sandbox is unready.
	failSandbox = false
	pCodex, err := mgr.SpawnHarnessPane(ws.ID, "/tmp", "tester", harness.Harness{Name: "codex", Command: "codex"}, "")
	if err != nil {
		t.Fatalf("SpawnHarnessPane codex: %v", err)
	}
	if _, err := mgr.ArchiveWorkspace(ws.ID); err != nil {
		t.Fatalf("ArchiveWorkspace: %v", err)
	}
	mu.Lock()
	gotArchiveCleaned := append([]cleanupCall(nil), cleaned...)
	mu.Unlock()
	if !slices.Contains(gotArchiveCleaned, cleanupCall{paneID: pCodex.ID, permanent: false}) {
		t.Fatalf("ArchiveWorkspace must call non-permanent CleanupPaneSandbox for %s: %v", pCodex.ID, gotArchiveCleaned)
	}
	if slices.Contains(gotArchiveCleaned, cleanupCall{paneID: pCodex.ID, permanent: true}) {
		t.Fatalf("ArchiveWorkspace must not permanently delete ownDir for %s: %v", pCodex.ID, gotArchiveCleaned)
	}
	failSandbox = true
	if _, err := mgr.ReviveWorkspace(ws.ID); err == nil || !strings.Contains(err.Error(), "host lacks srt") {
		t.Fatalf("ReviveWorkspace must fail closed when sandbox unready: %v", err)
	}
	if mgr.Controller(ws.ID) != nil {
		t.Fatalf("ReviveWorkspace must not leave live controller after fail-closed error")
	}

	// Once ready again, ReviveWorkspace re-wraps the codex pane cleanly.
	failSandbox = false
	if _, err := mgr.ReviveWorkspace(ws.ID); err != nil {
		t.Fatalf("ReviveWorkspace when ready: %v", err)
	}
	ctrl = mgr.Controller(ws.ID)
	deadline = time.Now().Add(4 * time.Second)
	for {
		out, _ := ctrl.CaptureText(pCodex.ID)
		if strings.Contains(string(out), "SANDBOXED_CODEX_OK") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("revived codex pane did not run wrapped command; screen:\n%s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 5. KillWorkspace permanently cleans up ownDir for all panes.
	if err := mgr.KillWorkspace(ws.ID); err != nil {
		t.Fatalf("KillWorkspace: %v", err)
	}
	mu.Lock()
	gotKillCleaned := append([]cleanupCall(nil), cleaned...)
	mu.Unlock()
	if !slices.Contains(gotKillCleaned, cleanupCall{paneID: pCodex.ID, permanent: true}) {
		t.Fatalf("KillWorkspace must invoke permanent CleanupPaneSandbox for %s: %v", pCodex.ID, gotKillCleaned)
	}
}
