package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// A database from before the device column (task #346) must take the use
// rows of a reveal, and keep the rows it has.
func TestRevealKey_OnADatabaseFromBeforeTheDeviceColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reg.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE key_uses (
  id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, scope TEXT NOT NULL, scope_id TEXT NOT NULL, at INTEGER NOT NULL,
  action TEXT NOT NULL, who TEXT NOT NULL DEFAULT '', workspace_id TEXT NOT NULL DEFAULT '', command TEXT NOT NULL DEFAULT '');
INSERT INTO key_uses (name, scope, scope_id, at, action) VALUES ('OLD', 'global', '', 1, 'used');`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 { // opened again, it stays as it is
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := KeyScope{Scope: KeyGlobal}
	id, err := st.AddKey(Key{KeyScope: at, Name: "A"}, "a-value", KeyUse{Name: "A", KeyScope: at, At: 2, Action: KeyAdded})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := st.RevealKey(id, KeyUse{Name: "A", KeyScope: at, At: 3, Action: KeyCopied, Who: "pat", Device: "Mac"}); err != nil || string(v) != "a-value" {
		t.Fatalf("%q %v", string(v), err)
	}
	uses, err := st.KeyUses([]KeyScope{at}, 10)
	if err != nil || len(uses) != 3 || uses[0].Device != "Mac" || uses[2].Name != "OLD" {
		t.Fatalf("%+v %v", uses, err)
	}
}

func TestRevealKey_GivesNoValueItCouldNotRecord(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := KeyScope{Scope: KeyGlobal}
	id, err := st.AddKey(Key{KeyScope: at, Name: "A"}, "a-value", KeyUse{Name: "A", KeyScope: at, Action: KeyAdded})
	if err != nil {
		t.Fatal(err)
	}
	// Nor is a reveal recorded that gave nothing.
	if v, err := st.RevealKey(id+1, KeyUse{Name: "B", KeyScope: at, Action: KeyShown}); !errors.Is(err, sql.ErrNoRows) || v != "" {
		t.Errorf("a key that is gone: %q %v", string(v), err)
	}
	if uses, _ := st.KeyUses([]KeyScope{at}, 10); len(uses) != 1 {
		t.Errorf("uses = %+v", uses)
	}
	if _, err := st.db.Exec(`CREATE TRIGGER no_uses BEFORE INSERT ON key_uses BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if v, err := st.RevealKey(id, KeyUse{Name: "A", KeyScope: at, Action: KeyShown}); err == nil || v != "" {
		t.Errorf("without a record: %q %v", string(v), err)
	}
}
