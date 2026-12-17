package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
)

const (
	convNow   = "11111111-1111-4111-8111-111111111111"
	convLeft  = "22222222-2222-4222-8222-222222222222"
	convOther = "33333333-3333-4333-8333-333333333333"
	brainNow  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	brainOld  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	brainElse = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

// docHost is a host with one session in a worktree of a repo, and every
// folder its documents may be in, beside folders they may not.
type docHost struct {
	t                                          *testing.T
	s                                          *Server
	st                                         *store.SQLite
	base, home, repo, tree, other, tmp, shared string
	walled                                     bool
}

func (h *docHost) put(path, text string) string {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *docHost) link(to, at string) string {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Symlink(to, at); err != nil {
		h.t.Fatal(err)
	}
	return at
}

func (h *docHost) git(args ...string) {
	h.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", h.repo, "-c", "user.name=Pat", "-c", "user.email=pat@example.invalid"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func (h *docHost) brain(id string) string {
	return filepath.Join(h.home, ".gemini", "antigravity-cli", "brain", id)
}

func newDocHost(t *testing.T) *docHost {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &docHost{t: t, base: base, home: filepath.Join(base, "home"), repo: filepath.Join(base, "repo"), tree: filepath.Join(base, "wt", "task-1"), other: filepath.Join(base, "wt", "task-2"), tmp: filepath.Join(base, "claude-1")}
	h.put(filepath.Join(h.repo, "README.md"), "# Repo\n")
	h.git("init", "-q")
	h.git("add", ".")
	h.git("commit", "-q", "-m", "one")
	h.git("worktree", "add", "-q", "-b", "task-1", h.tree)
	h.git("worktree", "add", "-q", "-b", "task-2", h.other)

	s, f, st := sessionsServer(t, h.repo)
	agents := agent.NewStore(filepath.Join(base, "agents"))
	s.agents, s.todoKeys = agents, &todos.Keys{}
	if err := errors.Join(st.CreateWindow("win-1", "Win"), st.SetWindowMember("ws-app", "win-1")); err != nil {
		t.Fatal(err)
	}
	states := filepath.Join(base, "state")
	h.put(filepath.Join(states, convNow+".state.json"), `{"acpSessions":{"`+convNow+`":"`+brainNow+`"}}`)
	h.put(filepath.Join(states, convLeft+".state.json"), `{"acpSessions":{"`+convLeft+`":"`+brainOld+`","x":"../../../secret"}}`)
	s.SetDocPlaces(DocPlaces{
		Home: h.home, ClaudeTmp: h.tmp,
		States: func(sess store.RunnerSession) []string {
			return []string{filepath.Join(states, sess.ConversationID()+".state.json"), filepath.Join(states, convLeft+".state.json"), filepath.Join(states, "none.json")}
		},
		Walled: func(string) bool { return h.walled },
	})
	s.SetRunners(f, rowsFor{sess: &store.RunnerSession{ID: "s1", Conversation: convNow, Left: []store.LeftConversation{{ID: convLeft}}, Cwd: h.tree, Worktree: h.tree, WorkspaceID: "ws-app"}})
	h.s, h.st = s, st
	return h
}

func (h *docHost) get(path string) (int, sessionDocView, string) {
	h.t.Helper()
	w := callSessions(h.t, h.s, "GET", "/v1/sessions/s1/document?path="+url.QueryEscape(path), "")
	var v sessionDocView
	var e struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return w.Code, v, e.Error
}

func (h *docHost) opens(name, path, text string) {
	h.t.Helper()
	if code, v, msg := h.get(path); code != http.StatusOK || v.Content != text || v.Size != int64(len(text)) || v.ModifiedAt < 1e12 || v.Name != filepath.Base(path) {
		h.t.Errorf("%s: %s: got %d %q %+v", name, path, code, msg, v)
	}
}

func (h *docHost) refuses(name, path string, code int, says string) {
	h.t.Helper()
	if got, v, msg := h.get(path); got != code || !strings.Contains(msg, says) || v.Content != "" {
		h.t.Errorf("%s: %s: want %d %q, got %d %q %q", name, path, code, says, got, msg, v.Content)
	}
}

func TestDocumentOpensFromEachAllowedFolder(t *testing.T) {
	h := newDocHost(t)
	for name, path := range map[string]string{
		"the session's worktree":        filepath.Join(h.tree, "docs", "a b.md"),
		"the repo's main folder":        filepath.Join(h.repo, "docs", "plan.markdown"),
		"another worktree of the repo":  filepath.Join(h.other, "notes.md"),
		"its brain folder":              filepath.Join(h.brain(brainNow), "checklist.md"),
		"a left conversation's brain":   filepath.Join(h.brain(brainOld), "older.md"),
		"its scratchpad":                filepath.Join(h.tmp, "-p", convNow, "scratchpad", "x.md"),
		"a left conversation's scratch": filepath.Join(h.tmp, "-p", convLeft, "scratchpad", "x.md"),
		"plans":                         filepath.Join(h.home, ".claude", "plans", "p.md"),
	} {
		h.put(path, "# "+name+"\n")
		h.opens(name, path, "# "+name+"\n")
	}
	h.put(filepath.Join(h.tree, "x.md"), "here")
	if _, v, _ := h.get("docs/../x.md"); v.Content != "here" || v.Path != filepath.Join(h.tree, "x.md") {
		t.Errorf("relative to the session's folder: %+v", v)
	}
	h.opens("home by ~", "~/.claude/plans/p.md", "# plans\n")
	h.link(filepath.Join(h.repo, "README.md"), filepath.Join(h.tree, "inside.md"))
	h.opens("a link from one allowed folder to another", filepath.Join(h.tree, "inside.md"), "# Repo\n")
}

func TestDocumentRefusesEverythingElse(t *testing.T) {
	h := newDocHost(t)
	secret := h.put(filepath.Join(h.home, ".ssh", "secret.md"), "SECRET")
	env := h.put(filepath.Join(h.tree, ".env"), "SECRET=1")
	const outside = "outside the folders"
	h.refuses("home", secret, http.StatusForbidden, outside)
	h.refuses("home, and not there: the same answer", filepath.Join(h.home, ".ssh", "none.md"), http.StatusForbidden, outside)
	h.refuses("dots", h.tree+"/../../home/.ssh/secret.md", http.StatusForbidden, outside)
	h.refuses("relative dots", "../../home/.ssh/secret.md", http.StatusForbidden, outside)
	h.refuses("another session's brain", h.put(filepath.Join(h.brain(brainElse), "x.md"), "SECRET"), http.StatusForbidden, outside)
	h.refuses("all of brain/", h.put(filepath.Join(h.brain(brainNow), "..", "x.md"), "SECRET"), http.StatusForbidden, outside)
	h.refuses("a folder a state file names that is no id", h.put(filepath.Join(h.home, "secret", "x.md"), "SECRET"), http.StatusForbidden, outside)
	h.refuses("another session's scratchpad", h.put(filepath.Join(h.tmp, "-p", convOther, "scratchpad", "x.md"), "SECRET"), http.StatusForbidden, outside)
	h.refuses("beside its scratchpad", h.put(filepath.Join(h.tmp, "-p", convNow, "x.md"), "SECRET"), http.StatusForbidden, outside)
	h.refuses("a folder whose name only starts like one", h.put(h.tree+"-x/x.md", "SECRET"), http.StatusForbidden, outside)

	h.refuses("a link out", h.link(secret, filepath.Join(h.tree, "out.md")), http.StatusForbidden, outside)
	h.link(filepath.Join(h.home, ".ssh"), filepath.Join(h.tree, "dir"))
	h.refuses("a linked folder out", filepath.Join(h.tree, "dir", "secret.md"), http.StatusForbidden, outside)
	h.refuses("a linked folder out, file not there: the same answer", filepath.Join(h.tree, "dir", "none.md"), http.StatusForbidden, outside)
	h.refuses("a link to nothing: the same answer", h.link(filepath.Join(h.home, "none.md"), filepath.Join(h.tree, "dead.md")), http.StatusForbidden, outside)

	const onlyMD = "Only markdown"
	h.refuses("not markdown", env, http.StatusUnsupportedMediaType, onlyMD)
	h.refuses("a link called .md to a file that is not", h.link(env, filepath.Join(h.tree, "env.md")), http.StatusUnsupportedMediaType, onlyMD)
	h.refuses("no path", "", http.StatusBadRequest, "name a file")

	h.refuses("missing", filepath.Join(h.tree, "none.md"), http.StatusNotFound, "This file is gone")
	h.refuses("missing folder", filepath.Join(h.tree, "no", "none.md"), http.StatusNotFound, "This file is gone")
	if err := os.Mkdir(filepath.Join(h.tree, "dir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.refuses("a folder", filepath.Join(h.tree, "dir.md"), http.StatusNotFound, "gone")
	if err := syscall.Mkfifo(filepath.Join(h.tree, "pipe.md"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.refuses("a pipe does not hold the request", filepath.Join(h.tree, "pipe.md"), http.StatusNotFound, "gone")
	h.refuses("too large", h.put(filepath.Join(h.tree, "big.md"), strings.Repeat("x", maxFileBytes+1)), http.StatusRequestEntityTooLarge, "too large")
	h.refuses("not text", h.put(filepath.Join(h.tree, "bin.md"), "\xff\xfe"), http.StatusUnsupportedMediaType, "UTF-8")
}

func TestDocumentFoldersASessionCannotWiden(t *testing.T) {
	h := newDocHost(t)
	secret := h.put(filepath.Join(h.home, "private", "x.md"), "SECRET")
	private := filepath.Dir(secret)
	// Its own brain folder and scratchpad turned into links.
	h.link(private, h.brain(brainNow))
	h.link(private, filepath.Join(h.tmp, "-p", convNow, "scratchpad"))
	h.refuses("a brain folder that is a link", filepath.Join(h.brain(brainNow), "x.md"), http.StatusForbidden, "outside")
	h.refuses("its target", secret, http.StatusForbidden, "outside")
	// Its worktree's entry in the repo's .git names another folder.
	h.put(filepath.Join(h.repo, ".git", "worktrees", "task-1", "gitdir"), filepath.Join(private, ".git")+"\n")
	h.refuses("a forged worktree", secret, http.StatusForbidden, "outside")
	// Its worktree's .git names another repo.
	other := filepath.Join(h.base, "elsewhere")
	h.put(filepath.Join(other, "x.md"), "SECRET")
	if out, err := exec.Command("git", "init", "-q", other).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	h.put(filepath.Join(h.tree, ".git"), "gitdir: "+filepath.Join(other, ".git")+"\n")
	h.refuses("a forged repo", filepath.Join(other, "x.md"), http.StatusForbidden, "outside")
	// A session that runs in home has no root there.
	h.s.runnerRows = rowsFor{sess: &store.RunnerSession{ID: "s1", Cwd: h.home}}
	h.refuses("home as the session's folder", secret, http.StatusForbidden, "outside")
	h.s.runnerRows = rowsFor{sess: &store.RunnerSession{ID: "s1", Cwd: "/"}}
	h.refuses("/ as the session's folder", secret, http.StatusForbidden, "outside")
}

func TestDocumentOfAWalledScratchpadSaysSo(t *testing.T) {
	h := newDocHost(t)
	path := filepath.Join(h.tmp, "-p", convNow, "scratchpad", "x.md")
	h.refuses("an open session's", path, http.StatusNotFound, "This file is gone")
	h.walled = true
	h.refuses("a walled session's", path, http.StatusNotFound, "behind walls")
	h.refuses("not its own", filepath.Join(h.tmp, "-p", convOther, "scratchpad", "x.md"), http.StatusForbidden, "outside")
}

func TestDocumentSaysWhetherItIsForThePerson(t *testing.T) {
	h := newDocHost(t)
	doc := h.put(filepath.Join(h.brain(brainNow), "a.md"), "a")
	says := func(meta string) *bool {
		if meta != "" {
			h.put(doc+".metadata.json", meta)
		}
		_, v, _ := h.get(doc)
		return v.UserFacing
	}
	if says("") != nil || says("{") != nil || says(`{"summary":"x"}`) != nil {
		t.Error("nothing said: absent")
	}
	if v := says(`{"userFacing":false}`); v == nil || *v {
		t.Error("false is said")
	}
	if v := says(`{"userFacing":true}`); v == nil || !*v {
		t.Error("true is said")
	}
}

func TestDocumentOfTheWindowsSharedFolder(t *testing.T) {
	h := newDocHost(t)
	win, ok, err := h.s.windowOfWorkspace("ws-app")
	if err != nil || !ok {
		t.Fatalf("the workspace has no window: %v", err)
	}
	dir, err := h.s.agents.EnsureShared(win.ID, win.Name)
	if err != nil {
		t.Fatal(err)
	}
	h.opens("shared", h.put(filepath.Join(dir, "radar", "2026-12-17-x.md"), "# Found\n"), "# Found\n")
}

func TestDocumentIsBehindTheLocalGate(t *testing.T) {
	s := gatedServer(t)
	if w := gateCall(s, "GET", "/v1/sessions/s1/document?path=/x.md", fromHere, nil); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("a local caller with no token: %d %s", w.Code, w.Body)
	}
	if w := gateCall(s, "GET", "/v1/panes/p/../../sessions/s1/document?path=/x.md", fromHere, nil); w.Code == http.StatusOK {
		t.Fatalf("dressed as a pane route: %d", w.Code)
	}
}

// logged is what the log says while work runs.
func logged(t *testing.T, work func()) string {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	work()
	return buf.String()
}

func TestDocumentThatCannotBeReadIsNotCalledGone(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may enter every folder")
	}
	h := newDocHost(t)
	locked := filepath.Dir(h.put(filepath.Join(h.tree, "locked", "x.md"), "x"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	said := logged(t, func() {
		h.refuses("a folder it may not enter", filepath.Join(locked, "x.md"), http.StatusInternalServerError, "could not be read")
		h.refuses("a missing one beside it", filepath.Join(h.tree, "x", "x.md"), http.StatusNotFound, "gone")
	})
	if strings.Count(said, "permission denied") != 1 {
		t.Errorf("the log says why, once: %q", said)
	}
}

func TestDocumentFoldersNotReadAreLogged(t *testing.T) {
	h := newDocHost(t)
	inOther := h.put(filepath.Join(h.other, "x.md"), "x")
	if said := logged(t, func() { h.opens("all read", inOther, "x") }); said != "" {
		t.Errorf("nothing to say: %q", said)
	}
	// A git that fails for the worktree list alone.
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(h.base, "bin")
	h.put(filepath.Join(bin, "git"), "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = worktree ] && { echo broken >&2; exit 1; }; done\nexec "+real+" \"$@\"\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	said := logged(t, func() {
		h.refuses("its worktrees are not known", inOther, http.StatusForbidden, "outside")
		h.opens("its own folder still opens", h.put(filepath.Join(h.tree, "y.md"), "y"), "y")
	})
	if !strings.Contains(said, "the worktrees of "+h.repo+" not listed") {
		t.Errorf("the log says why: %q", said)
	}
	// The window table gone.
	if err := h.st.Close(); err != nil {
		t.Fatal(err)
	}
	if said := logged(t, func() { h.opens("its own folder still opens", filepath.Join(h.tree, "y.md"), "y") }); !strings.Contains(said, "the window of workspace ws-app not read") {
		t.Errorf("the log says why: %q", said)
	}
}

// A task's worktree goes when the task has merged, its session's row stays.
func TestDocumentInTheSessionsOwnRemovedFolderIsGone(t *testing.T) {
	h := newDocHost(t)
	path := h.put(filepath.Join(h.tree, "docs", "x.md"), "# X\n")
	beside := h.tree + "-old"
	h.opens("while it is there", path, "# X\n")
	if err := os.RemoveAll(h.tree); err != nil {
		t.Fatal(err)
	}
	h.refuses("its own removed folder", path, http.StatusNotFound, "This file is gone")
	h.refuses("a folder whose name only starts like it", filepath.Join(beside, "x.md"), http.StatusForbidden, "outside the folders")
	h.refuses("a file above it", filepath.Join(filepath.Dir(h.tree), "x.md"), http.StatusForbidden, "outside the folders")
	h.opens("the repo still opens", filepath.Join(h.repo, "README.md"), "# Repo\n")

	h.link(h.tree, h.tree) // a folder that cannot be followed is not called gone
	said := logged(t, func() {
		h.refuses("its own folder, unreadable", path, http.StatusInternalServerError, "could not be read")
	})
	if !strings.Contains(said, "not followed") {
		t.Errorf("the log does not say why: %q", said)
	}
}
