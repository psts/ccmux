package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// A database from before the mark: its keys are kept, and none of them asks.
func TestKeysFromBeforeTheMarkDoNotAsk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ccmux.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddKey(Key{KeyScope: KeyScope{Scope: KeyGlobal}, Name: "A", Note: "n", Ask: true}, "v", KeyUse{Name: "A", Action: KeyAdded}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE keys DROP COLUMN ask; DROP TABLE key_asks`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // and opening it again changes nothing
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	defer s.Close()
	k, err := s.Key(1)
	if err != nil || k.Name != "A" || k.Note != "n" || k.Ask {
		t.Fatalf("the key after the migration: %+v, %v", k, err)
	}
	if got, err := s.UseKeys([]Key{*k}, nil, KeyUse{At: 1}); err != nil || got[0].Value != "v" {
		t.Errorf("its value: %v, %v", got, err)
	}
}

// The store itself refuses, whatever the rules above it made of the key.
func TestAKeyThatAsksIsNotHandedOutOrChangedWithoutAYes(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ccmux.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"PLAIN", "ASKS"} {
		if _, err := s.AddKey(Key{KeyScope: KeyScope{Scope: KeyGlobal}, Name: name, Ask: name == "ASKS"}, "v", KeyUse{Name: name, Action: KeyAdded}); err != nil {
			t.Fatal(err)
		}
	}
	stale := []Key{{ID: 1, Name: "PLAIN"}, {ID: 2, Name: "ASKS"}} // read before the mark was set
	if got, err := s.UseKeys(stale, nil, KeyUse{At: 1}); !errors.Is(err, ErrKeyAsks) || got != nil {
		t.Errorf("without a yes: %v, %v", got, err)
	}
	if got, err := s.UseKeys(stale, &Approval{AskID: 7}, KeyUse{At: 1}); !errors.Is(err, ErrAskTaken) || got != nil {
		t.Errorf("with a yes that is not there: %v, %v", got, err)
	}
	off, value := false, Secret("other")
	for _, c := range []KeyChange{{Ask: &off}, {Value: &value}} {
		if err := s.ChangeKey(2, c, KeyUse{At: 1}); !errors.Is(err, ErrKeyAsks) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if err := s.ChangeKey(9, KeyChange{Ask: &off}, KeyUse{At: 1}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a key that is not there: %v", err)
	}
}
