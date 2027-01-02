package keys

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

const marker = "MARKER-value-0001"

func newBook(t *testing.T) (*Book, *store.SQLite) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Book{Store: st}, st
}

func kindOf(err error) int {
	var p *Problem
	if errors.As(err, &p) {
		return p.Kind
	}
	return 0
}

var (
	repoA  = Scopes("/r/a", "w1")
	repoB  = Scopes("/r/b", "w1")
	agentW = Scopes("", "w1")
)

func mustAdd(t *testing.T, b *Book, at store.KeyScope, name, value string) *store.Key {
	t.Helper()
	k, err := b.Add(store.Key{KeyScope: at, Name: name, Note: "what it is for"}, store.Secret(value), "pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestTheClosestLevelWins(t *testing.T) {
	b, _ := newBook(t)
	repo, window, global := repoA[0], repoA[1], repoA[2]
	mustAdd(t, b, global, "API", "global-value")
	mustAdd(t, b, window, "API", "window-value")
	mustAdd(t, b, repo, "API", "repo-value-a")
	mustAdd(t, b, global, "ONLY_GLOBAL", "g-value-1")

	for name, c := range map[string]struct {
		scopes []store.KeyScope
		want   string
	}{"its own repo": {repoA, "repo-value-a"}, "another repo in the window": {repoB, "window-value"}, "an agent": {agentW, "window-value"}, "another window": {Scopes("/r/c", "w2"), "global-value"}, "no window": {Scopes("/r/c", ""), "global-value"}} {
		got, err := b.Use(c.scopes, []string{"API"}, Caller{Who: "s"})
		if err != nil || len(got) != 1 || string(got[0].Value) != c.want {
			t.Errorf("%s: %d values, %v; want %s", name, len(got), err, c.want)
		}
	}

	list, err := b.List(repoA)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]string{}
	for _, e := range list {
		by[e.Scope+" "+e.Name] = e.ReplacedBy
	}
	want := map[string]string{"repo API": "", "window API": "repo", "global API": "repo", "global ONLY_GLOBAL": ""}
	if fmt.Sprint(by) != fmt.Sprint(want) {
		t.Fatalf("the list = %v, want %v", by, want)
	}
}

func TestAnotherReposKeyIsRefusedAndNotSpokenOf(t *testing.T) {
	b, st := newBook(t)
	mustAdd(t, b, repoB[0], "B_ONLY", marker)
	mustAdd(t, b, repoA[0], "MINE", "my-value-1")
	_, err := b.Use(repoA, []string{"MINE", "B_ONLY", "NOWHERE"}, Caller{Who: "s"})
	if kindOf(err) != Missing || err.Error() != "this session has no key named B_ONLY, NOWHERE" {
		t.Fatalf("err = %v", err)
	}
	// All or none: MINE was not handed out, so no use of it is recorded.
	if uses, _ := st.KeyUses(repoA, 10); len(uses) != 1 || uses[0].Action != store.KeyAdded {
		t.Fatalf("uses = %+v", uses)
	}
}

func TestWhatAKeyMayBe(t *testing.T) {
	b, st := newBook(t)
	at := repoA[0]
	for _, name := range []string{"", "1A", "A-B", "A B", "A=B", "PATH", "LD_PRELOAD", "GIT_SSH", "CCMUX_PANE_TOKEN", strings.Repeat("A", 65)} {
		if _, err := b.Add(store.Key{KeyScope: at, Name: name, Note: ""}, "a-value-1", "p"); kindOf(err) != Invalid {
			t.Errorf("name %q: %v", name, err)
		}
	}
	for _, note := range []string{"two\nlines", "tab\there", "line sep", strings.Repeat("ö", 81)} {
		if _, err := b.Add(store.Key{KeyScope: at, Name: "OK", Note: note}, "a-value-1", "p"); kindOf(err) != Invalid {
			t.Errorf("note %q: %v", note, err)
		}
	}
	for _, v := range []string{"", "  ", "a\x00b", strings.Repeat("x", maxValue+1)} {
		if _, err := b.Add(store.Key{KeyScope: at, Name: "OK", Note: ""}, store.Secret(v), "p"); kindOf(err) != Invalid {
			t.Errorf("a value of %d bytes: %v", len(v), err)
		}
	}
	mustAdd(t, b, at, "OK", "a-value-1")
	if _, err := b.Add(store.Key{KeyScope: at, Name: "OK", Note: ""}, "a-value-2", "p"); kindOf(err) != Conflict {
		t.Errorf("the same name again: %v", err)
	}
	// A name refused since it was saved is refused at use too, and not listed.
	if _, err := st.AddKey(store.Key{KeyScope: at, Name: "LD_PRELOAD"}, "/evil.so", store.KeyUse{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Use(repoA, []string{"LD_PRELOAD"}, Caller{}); kindOf(err) != Invalid {
		t.Errorf("a denied name at use: %v", err)
	}
	if list, _ := b.Usable(repoA); len(list) != 1 || list[0].Name != "OK" {
		t.Errorf("usable = %+v", list)
	}
}

// A harness's own key is a key like any other; its switches are not.
func TestAHarnesssOwnKeyCanBeStoredAndUsed(t *testing.T) {
	b, _ := newBook(t)
	names := []string{"CLAUDE_CODE_OAUTH_TOKEN", "CODEX_API_KEY", "OPENCODE_API_KEY"}
	for _, name := range names {
		mustAdd(t, b, repoA[0], name, "a-value-1")
	}
	if list, err := b.Usable(repoA); err != nil || len(list) != len(names) {
		t.Errorf("usable = %+v, %v", list, err)
	}
	if CheckName("OPENCODE_CONFIG_CONTENT") == nil {
		t.Error("OpenCode's settings can be stored as a key")
	}
}

func TestChangeAndDeleteKeepTheRecord(t *testing.T) {
	b, st := newBook(t)
	clock := time.UnixMilli(1_800_000_000_000)
	b.Now = func() time.Time { return clock }
	k := mustAdd(t, b, repoA[0], "API", "first-value")
	clock = clock.Add(time.Minute)
	note, value := " new note ", store.Secret("second-value")
	got, err := b.Change(k.ID, store.KeyChange{Note: &note}, "dasha@example.com")
	if err != nil || got.Note != "new note" || got.UpdatedAt != clock.UnixMilli() {
		t.Fatalf("change the note = %+v, %v", got, err)
	}
	if _, err := b.Change(k.ID, store.KeyChange{Value: &value}, "dasha@example.com"); err != nil {
		t.Fatal(err)
	}
	if v, err := b.Use(repoA, []string{"API", "API"}, Caller{Who: "app", WorkspaceID: "ws1", Command: "run second-value"}); err != nil || len(v) != 1 || v[0].Value != value {
		t.Fatalf("use = %d values, %v", len(v), err)
	}
	if saved, _ := st.Key(k.ID); saved.Note != "new note" || saved.LastUsedAt != clock.UnixMilli() {
		t.Fatalf("saved = %+v", saved)
	}
	if _, err := b.Change(k.ID, store.KeyChange{}, "p"); kindOf(err) != Invalid {
		t.Fatalf("nothing to change: %v", err)
	}
	if err := b.Delete(k.ID, "pat@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(k.ID, "pat@example.com"); kindOf(err) != Missing {
		t.Fatalf("deleted twice: %v", err)
	}
	uses, err := b.Uses(repoA)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, u := range uses {
		said = append(said, u.Who+" "+u.Action+" "+u.Name+" "+u.Command)
	}
	want := []string{"pat@example.com deleted API ", "app used API run [API]", "dasha@example.com changed API ", "dasha@example.com changed API ", "pat@example.com added API "}
	if fmt.Sprint(said) != fmt.Sprint(want) {
		t.Fatalf("uses = %q", said)
	}
	clock = clock.Add(91 * 24 * time.Hour)
	if uses, _ := b.Uses(repoA); len(uses) != 0 {
		t.Fatalf("after 90 days: %+v", uses)
	}
}

// A value is never in what a list, an error or a printed struct shows.
func TestAValueIsNeverShown(t *testing.T) {
	b, _ := newBook(t)
	k := mustAdd(t, b, repoA[0], "API", marker)
	got, err := b.Use(repoA, []string{"API"}, Caller{Who: "s", Command: "echo " + marker})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := b.List(repoA)
	uses, _ := b.Uses(repoA)
	_, taken := b.Add(store.Key{KeyScope: repoA[0], Name: "API", Note: ""}, marker, "p")
	_, long := b.Add(store.Key{KeyScope: repoA[0], Name: "API2", Note: ""}, store.Secret(strings.Repeat(marker, 5000)), "p")
	asJSON, _ := json.Marshal([]any{k, got, list, uses})
	for _, text := range []string{string(asJSON), fmt.Sprintf("%v %+v %#v %s", got, got, got, got), fmt.Sprint(k, list, uses, taken, long)} {
		if strings.Contains(text, marker) {
			t.Fatalf("a value is in %.300s", text)
		}
	}
}
