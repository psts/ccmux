package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/repodocs"
	"ccmux.dev/ccmuxd/internal/store"
)

// convOtherRepo is the conversation of the other workspace's lead.
const convOtherRepo = "22222222-2222-4222-8222-22222222abcd"

func newRepoDocsHost(t *testing.T) *docHost {
	t.Helper()
	h := newDocHost(t)
	h.s.SetRepoDocs(h.st)
	// Wire a real SQLite runnerRows + sessions so RunnerSessions() works for recent scanning.
	lead := store.RunnerSession{
		ID:           "s-lead",
		Name:         "app-lead",
		Conversation: convNow,
		Cwd:          h.repo,
		Wanted:       store.SessionRunning,
		WorkspaceID:  "ws-app",
		Kind:         store.SessionLead,
		PaneID:       "p-lead",
		CreatedAt:    1000,
	}
	other := store.RunnerSession{
		ID:           "s-other",
		Name:         "other-lead",
		Conversation: convOtherRepo,
		Cwd:          h.other,
		Wanted:       store.SessionRunning,
		WorkspaceID:  "ws-other",
		Kind:         store.SessionLead,
		PaneID:       "p-other",
		CreatedAt:    1000,
	}
	for _, sess := range []store.RunnerSession{lead, other} {
		if err := h.st.AddRunnerSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	h.s.runnerRows = h.st
	return h
}

func TestRepoDocs_ListIncludesRepoDocsAndRecentSessionDocs(t *testing.T) {
	h := newRepoDocsHost(t)

	// One saved repo doc in .ccmux/docs/
	h.put(filepath.Join(h.repo, ".ccmux", "docs", "design.md"), "---\ntitle: Saved Design\nstatus: active\n---\n\n# Saved\n")

	// Brain docs: one user-facing, one userFacing=false, one in .system_generated, one in scratch
	bdir := h.brain(brainNow)
	h.put(filepath.Join(bdir, "plan.md"), "# Brain Plan\nDetails\n")
	h.put(filepath.Join(bdir, "internal.md"), "# Internal\n")
	h.put(filepath.Join(bdir, "internal.md.metadata.json"), `{"userFacing":false}`)
	h.put(filepath.Join(bdir, ".system_generated", "log.md"), "# Sys\n")
	h.put(filepath.Join(bdir, "scratch", "tmp.md"), "# Scratch\n")

	// Plans in ~/.claude/plans: Claude Code keeps every repo's there. The
	// transcript that carries a plan's slug says whose it is.
	h.put(filepath.Join(h.home, ".claude", "plans", "roadmap.md"), "# Roadmap\n")
	h.put(filepath.Join(h.home, ".claude", "plans", "theirs.md"), "# Theirs\n")
	h.put(filepath.Join(h.home, ".claude", "plans", "nobody.md"), "# Nobody\n")
	h.put(filepath.Join(h.home, ".claude", "projects", "-repo", convNow+".jsonl"),
		`{"type":"user"}`+"\n"+`{"type":"assistant","slug":"roadmap","x":"see theirs.md and /home/x/.claude/plans/nobody.md"}`+"\n")
	h.put(filepath.Join(h.home, ".claude", "projects", "-other", convOtherRepo+".jsonl"), `{"type":"user","slug":"theirs"}`+"\n")

	// Symlink in brain pointing outside should be ignored
	outside := h.put(filepath.Join(h.base, "outside.md"), "# Outside\n")
	h.link(outside, filepath.Join(bdir, "escape.md"))

	w := callSessions(t, h.s, "GET", "/v1/workspaces/ws-app/docs", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /docs: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Dir     string          `json:"dir"`
		Tracked bool            `json:"tracked"`
		Docs    []repodocs.Doc  `json:"docs"`
		Recent  []recentDocView `json:"recent"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Tracked || resp.Dir != filepath.Join(h.repo, ".ccmux", "docs") {
		t.Fatalf("unexpected dir/tracked: %q %v", resp.Dir, resp.Tracked)
	}
	if len(resp.Docs) != 1 || resp.Docs[0].Name != "design.md" || resp.Docs[0].Title != "Saved Design" {
		t.Fatalf("unexpected docs: %+v", resp.Docs)
	}
	if len(resp.Recent) != 2 {
		t.Fatalf("want 2 recent docs (brain plan + claude plans), got %d: %+v", len(resp.Recent), resp.Recent)
	}
	names := map[string]string{}
	for _, r := range resp.Recent {
		names[r.Name] = r.Source
	}
	if names["plan.md"] != "brain" || names["roadmap.md"] != "plans" {
		t.Fatalf("unexpected recent sources: %+v", names)
	}

	theirs := h.s.recentSessionDocs(&model.Workspace{ID: "ws-other", RepoPath: h.other}, filepath.Join(h.other, ".ccmux", "docs"))
	resp.Recent = theirs
	if len(resp.Recent) != 1 || resp.Recent[0].Name != "theirs.md" || resp.Recent[0].SessionID != "s-other" {
		t.Fatalf("the other workspace should list only its own plan: %+v", resp.Recent)
	}
}

func TestRepoDocs_ToggleSettingsWithoutDeletingFiles(t *testing.T) {
	h := newRepoDocsHost(t)
	h.put(filepath.Join(h.repo, ".ccmux", "docs", "untracked.md"), "# Untracked\n")
	h.put(filepath.Join(h.repo, "docs", "tracked.md"), "# Tracked\n")

	// Switch to tracked=true
	w := callSessions(t, h.s, "PUT", "/v1/workspaces/ws-app/docs/settings", `{"tracked":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT settings true: %d %s", w.Code, w.Body.String())
	}
	var setResp struct {
		Dir     string `json:"dir"`
		Tracked bool   `json:"tracked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &setResp); err != nil {
		t.Fatal(err)
	}
	if !setResp.Tracked || setResp.Dir != filepath.Join(h.repo, "docs") {
		t.Fatalf("unexpected settings resp: %+v", setResp)
	}

	// List now shows tracked.md, and untracked.md still exists on disk
	w = callSessions(t, h.s, "GET", "/v1/workspaces/ws-app/docs", "")
	if !strings.Contains(w.Body.String(), `"tracked.md"`) || strings.Contains(w.Body.String(), `"untracked.md"`) {
		t.Fatalf("expected tracked.md only in tracked mode: %s", w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(h.repo, ".ccmux", "docs", "untracked.md")); err != nil {
		t.Fatalf("untracked.md was deleted on toggle: %v", err)
	}

	// Switch back to tracked=false -> ensures .git/info/exclude and preserves docs/tracked.md
	w = callSessions(t, h.s, "PUT", "/v1/workspaces/ws-app/docs/settings", `{"tracked":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT settings false: %d %s", w.Code, w.Body.String())
	}
	ex, err := os.ReadFile(filepath.Join(h.repo, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(ex), ".ccmux/docs/") {
		t.Fatalf("expected .ccmux/docs/ in exclude: %v %q", err, ex)
	}
	if _, err := os.Stat(filepath.Join(h.repo, "docs", "tracked.md")); err != nil {
		t.Fatalf("tracked.md was deleted on toggle: %v", err)
	}
}

func TestRepoDocs_PromoteAndReadAndDelete(t *testing.T) {
	h := newRepoDocsHost(t)
	brainPlan := h.put(filepath.Join(h.brain(brainNow), "plan.md"), "# Big Plan\nSteps here\n")
	outside := h.put(filepath.Join(h.base, "secret.md"), "# Secret\n")

	// Promote allowed session doc
	body, _ := json.Marshal(map[string]string{
		"sessionId": "s-lead",
		"path":      brainPlan,
		"name":      "Big Plan.md",
	})
	w := callSessions(t, h.s, "POST", "/v1/workspaces/ws-app/docs/promote", string(body))
	if w.Code != http.StatusCreated {
		t.Fatalf("POST promote: %d %s", w.Code, w.Body.String())
	}
	var saved repodocs.Doc
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Name != "big-plan.md" || saved.Title != "Big Plan" || saved.Author != "app-lead" {
		t.Fatalf("unexpected saved doc: %+v", saved)
	}

	// Read promoted doc via GET /file
	w = callSessions(t, h.s, "GET", "/v1/workspaces/ws-app/docs/file?name="+url.QueryEscape(saved.Name), "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET file: %d %s", w.Code, w.Body.String())
	}
	var content repodocs.DocContent
	if err := json.Unmarshal(w.Body.Bytes(), &content); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content.Content, "# Big Plan") || !strings.Contains(content.Content, "title: \"Big Plan\"") {
		t.Fatalf("unexpected file content: %q", content.Content)
	}

	// Promote refuses path outside session's roots
	badPath, _ := json.Marshal(map[string]string{"sessionId": "s-lead", "path": outside})
	w = callSessions(t, h.s, "POST", "/v1/workspaces/ws-app/docs/promote", string(badPath))
	if w.Code != http.StatusForbidden {
		t.Fatalf("promote outside path = %d, want 403", w.Code)
	}

	// Promote refuses session from another workspace
	otherSess, _ := json.Marshal(map[string]string{"sessionId": "s-other", "path": brainPlan})
	w = callSessions(t, h.s, "POST", "/v1/workspaces/ws-app/docs/promote", string(otherSess))
	if w.Code != http.StatusForbidden {
		t.Fatalf("promote other workspace session = %d, want 403", w.Code)
	}

	// Delete refuses traversal and symlink
	w = callSessions(t, h.s, "DELETE", "/v1/workspaces/ws-app/docs/file?name="+url.QueryEscape("../README.md"), "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("delete traversal = %d, want 400", w.Code)
	}
	h.link(outside, filepath.Join(h.repo, ".ccmux", "docs", "link.md"))
	w = callSessions(t, h.s, "DELETE", "/v1/workspaces/ws-app/docs/file?name=link.md", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("delete symlink = %d, want 403", w.Code)
	}

	// Delete real doc succeeds
	w = callSessions(t, h.s, "DELETE", "/v1/workspaces/ws-app/docs/file?name="+url.QueryEscape(saved.Name), "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete real doc = %d, want 204", w.Code)
	}
	w = callSessions(t, h.s, "GET", "/v1/workspaces/ws-app/docs/file?name="+url.QueryEscape(saved.Name), "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET after delete = %d, want 404", w.Code)
	}
}

func TestRepoDocs_RefusesAgentWorkspaceAndPopulatesReader(t *testing.T) {
	h := newRepoDocsHost(t)
	if err := h.st.SaveWorkspace(&model.Workspace{ID: "ws-radar", Name: "radar", RepoPath: h.base, Agent: "radar", Status: model.StatusCold}); err != nil {
		t.Fatal(err)
	}
	if err := h.s.mgr.Start(); err != nil {
		t.Fatal(err)
	}
	w := callSessions(t, h.s, "GET", "/v1/workspaces/ws-radar/docs", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("GET docs on agent workspace = %d, want 400", w.Code)
	}

	// Sync runner pane for lead session and check readerOfPane
	sess, err := h.st.RunnerSession("s-lead")
	if err != nil || sess == nil {
		t.Fatalf("RunnerSession s-lead: %v", err)
	}
	h.s.mgr.SyncRunnerPane(*sess)
	reader := h.s.readerOfPane("p-lead", "")
	if reader.DocsDir != filepath.Join(h.repo, ".ccmux", "docs") || reader.DocsTracked {
		t.Fatalf("readerOfPane docs = (%q, %v), want (.ccmux/docs, false)", reader.DocsDir, reader.DocsTracked)
	}
	// Agent session gets empty DocsDir
	agentSess := store.RunnerSession{
		ID:          "s-radar",
		Cwd:         h.base,
		Wanted:      store.SessionRunning,
		WorkspaceID: "ws-radar",
		Kind:        store.SessionAgent,
		PaneID:      "p-radar",
		CreatedAt:   1000,
	}
	if err := h.st.AddRunnerSession(agentSess); err != nil {
		t.Fatal(err)
	}
	h.s.mgr.SyncRunnerPane(agentSess)
	agentReader := h.s.readerOfPane("p-radar", "")
	if !agentReader.Agent || agentReader.DocsDir != "" {
		t.Fatalf("agent readerOfPane = %+v, want Agent=true and empty DocsDir", agentReader)
	}
}
