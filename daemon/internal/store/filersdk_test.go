package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// oldRegistry writes a registry from before filer_sdk: three parts (one
// waiting with no SDK, one waiting with its own SDK, one started) and the
// old builder SDK setting.
func oldRegistry(t *testing.T, oldSetting string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE task_parts (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id INTEGER NOT NULL,
			repo_path TEXT NOT NULL, plan TEXT NOT NULL, status TEXT NOT NULL, note TEXT DEFAULT '', filed_by TEXT DEFAULT '',
			branch TEXT DEFAULT '', worktree TEXT DEFAULT '', pane_id TEXT DEFAULT '', created_at INTEGER, updated_at INTEGER,
			started_at INTEGER DEFAULT 0, finished_at INTEGER DEFAULT 0, sdk TEXT DEFAULT '', UNIQUE (task_id, repo_path))`,
		`INSERT INTO task_parts (task_id, repo_path, plan, status, created_at, updated_at) VALUES (1, '/r/wait', 'w', 'pending', 1, 1)`,
		`INSERT INTO task_parts (task_id, repo_path, plan, status, sdk, created_at, updated_at) VALUES (1, '/r/own', 'o', 'pending', 'claude', 1, 1)`,
		`INSERT INTO task_parts (task_id, repo_path, plan, status, sdk, started_at, created_at, updated_at) VALUES (2, '/r/ran', 'r', 'running', '', 5, 1, 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if oldSetting != "" {
		if _, err := db.Exec(`INSERT INTO settings (key, value) VALUES ('task_builder_sdk', ?)`, oldSetting); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func filersOf(t *testing.T, st *SQLite) map[string]string {
	t.Helper()
	parts, err := st.Parts()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range parts {
		out[p.RepoPath] = p.FilerSDK
	}
	return out
}

// A waiting part with no SDK of its own keeps building where it would have:
// its filer becomes the old setting's SDK. A part with its own SDK, or one
// already started, is left alone, and the old setting is gone.
func TestMigratePartFilerSDK_WaitingPartsKeepTheOldSetting(t *testing.T) {
	for _, k := range []struct{ old, want string }{{"antigravity", "antigravity"}, {"claude", "claude"}, {"", "claude"}} {
		path := oldRegistry(t, k.old)
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		got := filersOf(t, st)
		if got["/r/wait"] != k.want || got["/r/own"] != "" || got["/r/ran"] != "" {
			t.Errorf("old setting %q: filers = %v, want the waiting part on %q", k.old, got, k.want)
		}
		if v, err := st.GetSetting("task_builder_sdk"); err != nil || v != "" {
			t.Errorf("old setting %q still stored as %q, %v", k.old, v, err)
		}
		st.Close()
	}
}

// The backfill runs once: a registry opened again (with the old setting put
// back by hand) changes nothing.
func TestMigratePartFilerSDK_RunsOnce(t *testing.T) {
	path := oldRegistry(t, "antigravity")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("task_builder_sdk", "claude"); err != nil {
		t.Fatal(err)
	}
	parts, _ := st.Parts()
	for _, p := range parts {
		if p.RepoPath == "/r/wait" {
			p.FilerSDK = ""
			if ok, err := st.SavePart(p); err != nil || !ok {
				t.Fatalf("save = %v, %v", ok, err)
			}
		}
	}
	st.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got := filersOf(t, again); got["/r/wait"] != "" {
		t.Fatalf("second open backfilled again: %v", got)
	}
	if v, _ := again.GetSetting("task_builder_sdk"); v != "claude" {
		t.Fatalf("second open touched the settings: %q", v)
	}
}

// A part filed now saves its filer on both ways in, and a save keeps it.
func TestParts_FilerSDKRoundTrip(t *testing.T) {
	st := taskStore(t)
	id, err := st.AddTaskWithParts(Task{Title: "f", Status: "waiting"}, []Part{
		{RepoPath: "/r/app", Plan: "a", Status: "pending", FilerSDK: SDKAntigravity}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPart(Part{TaskID: id, RepoPath: "/r/web", Plan: "c", Status: "pending", FilerSDK: SDKClaude}); err != nil {
		t.Fatal(err)
	}
	got := filersOf(t, st)
	if got["/r/app"] != SDKAntigravity || got["/r/web"] != SDKClaude {
		t.Fatalf("filers = %v", got)
	}
}
