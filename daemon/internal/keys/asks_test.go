package keys

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

// askBook is a book with a clock and three keys on repo a: PROD and LIVE ask
// first, TEST does not.
type askBook struct {
	*Book
	st   *store.SQLite
	at   time.Time
	path string
	ids  map[string]int64
}

func newAskBook(t *testing.T) *askBook {
	t.Helper()
	a := &askBook{path: filepath.Join(t.TempDir(), "reg.db"), at: time.UnixMilli(1_800_000_000_000), ids: map[string]int64{}}
	a.open(t)
	for _, name := range []string{"PROD", "LIVE", "TEST"} {
		k, err := a.Add(store.Key{KeyScope: repoA[0], Name: name, Note: "for " + name, Ask: name != "TEST"}, store.Secret(marker+name), "pat")
		if err != nil {
			t.Fatal(err)
		}
		a.ids[name] = k.ID
	}
	return a
}

// open opens the database, again for a daemon that restarts.
func (a *askBook) open(t *testing.T) {
	t.Helper()
	if a.st != nil {
		a.st.Close()
	}
	st, err := store.Open(a.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a.st, a.Book = st, &Book{Store: st, Now: func() time.Time { return a.at }}
}

// from is a run in a pane.
func from(pane string, argv ...string) Caller {
	c := Caller{Who: "app", WorkspaceID: "ws1", PaneID: pane, SessionID: "s-" + pane, Command: strings.Join(argv, " ")}
	for _, a := range argv {
		c.Argv = append(c.Argv, []byte(a))
	}
	return c
}

// run is how a run went: "used", "new ask", "waiting", or the refusal.
func (a *askBook) run(t *testing.T, c Caller, names ...string) string {
	t.Helper()
	got, err := a.Use(repoA, names, c)
	var w *Waiting
	var p *Problem
	switch {
	case err == nil && len(got) == len(names):
		return "used"
	case len(got) > 0:
		t.Fatalf("values came with %v", err)
	case errors.As(err, &w) && w.New:
		return "new ask"
	case errors.As(err, &w):
		return "waiting"
	case errors.As(err, &p) && p.Kind == Denied:
		return "denied"
	}
	return fmt.Sprint(err)
}

func (a *askBook) want(t *testing.T, want string, c Caller, names ...string) {
	t.Helper()
	if got := a.run(t, c, names...); got != want {
		t.Fatalf("%v with %v: %s, want %s", c.Command, names, got, want)
	}
}

// answer answers the newest open ask.
func (a *askBook) answer(t *testing.T, allow bool) int64 {
	t.Helper()
	list, _, err := a.Asks()
	if err != nil || len(list) == 0 {
		t.Fatalf("open asks: %v, %v", list, err)
	}
	id := list[len(list)-1].ID
	if _, err := a.Answer(id, allow, "dasha", "iPhone"); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAnApprovalIsForOnePaneTheseKeysAndThisCommandOnce(t *testing.T) {
	a := newAskBook(t)
	c := from("p1", "./deploy", "a b")
	a.want(t, "used", c, "TEST")
	a.want(t, "new ask", c, "TEST", "PROD") // TEST alone asks nobody, and is not given with PROD
	a.want(t, "waiting", c, "PROD", "TEST") // the order of the names is no matter
	a.answer(t, true)
	for what, other := range map[string]func() string{
		"another pane":            func() string { return a.run(t, from("p2", "./deploy", "a b"), "PROD", "TEST") },
		"other arguments":         func() string { return a.run(t, from("p1", "./deploy", "a", "b"), "PROD", "TEST") },
		"fewer keys":              func() string { return a.run(t, c, "PROD") },
		"another key beside them": func() string { return a.run(t, c, "PROD", "TEST", "LIVE") },
	} {
		if got := other(); got != "new ask" {
			t.Errorf("%s: %s, want an ask of its own", what, got)
		}
	}
	a.open(t) // the daemon restarts
	a.want(t, "used", c, "PROD", "TEST")
	a.want(t, "new ask", c, "PROD", "TEST")
}

func TestTwoRunsAtOnceShareOneAskAndOneUse(t *testing.T) {
	a := newAskBook(t)
	c := from("p1", "./deploy")
	both := func() map[string]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		got := map[string]int{}
		for range 8 {
			wg.Go(func() {
				how := a.run(t, c, "PROD")
				mu.Lock()
				defer mu.Unlock()
				got[how]++
			})
		}
		wg.Wait()
		return got
	}
	if got := both(); got["new ask"] != 1 || got["waiting"] != 7 {
		t.Fatalf("eight runs: %v, want one ask", got)
	}
	a.answer(t, true)
	if got := both(); got["used"] != 1 || got["new ask"] != 1 || got["waiting"] != 6 {
		t.Fatalf("eight runs after a yes: %v, want one use", got)
	}
}

func TestAsksAndApprovalsRunOut(t *testing.T) {
	a := newAskBook(t)
	c := from("p1", "./deploy")
	a.want(t, "new ask", c, "PROD")
	a.at = a.at.Add(askFor - time.Millisecond)
	a.want(t, "waiting", c, "PROD")
	a.at = a.at.Add(time.Millisecond)
	if list, ended, err := a.Asks(); len(list) != 0 || !ended || err != nil {
		t.Fatalf("after an hour: %v %v %v", list, ended, err)
	}
	if _, err := a.Answer(1, true, "dasha", ""); kindOf(err) != Conflict || !strings.Contains(err.Error(), "is over") {
		t.Fatalf("an answer too late: %v", err)
	}
	a.want(t, "new ask", c, "PROD")
	a.answer(t, true)
	a.at = a.at.Add(allowedFor)
	a.want(t, "new ask", c, "PROD")
	a.answer(t, true)
	a.at = a.at.Add(allowedFor - time.Millisecond)
	a.want(t, "used", c, "PROD")
}

func TestANoHoldsForTenMinutesAndTheFirstAnswerCounts(t *testing.T) {
	a := newAskBook(t)
	c := from("p1", "./deploy")
	a.want(t, "new ask", c, "PROD")
	id := a.answer(t, false)
	if _, err := a.Answer(id, true, "pat", "Mac"); kindOf(err) != Conflict || err.Error() != "dasha has answered this already: denied" {
		t.Fatalf("a second answer: %v", err)
	}
	a.want(t, "denied", c, "PROD")
	a.at = a.at.Add(deniedFor - time.Millisecond)
	a.want(t, "denied", c, "PROD")
	a.at = a.at.Add(time.Millisecond)
	a.want(t, "new ask", c, "PROD")
}

func TestAChangedKeyEndsItsAsks(t *testing.T) {
	on, note, value := true, "other", store.Secret("another-value")
	for what, change := range map[string]func(a *askBook) error{
		"its note": func(a *askBook) error {
			_, err := a.Change(a.ids["PROD"], store.KeyChange{Note: &note}, "p")
			return err
		},
		"its value": func(a *askBook) error {
			_, err := a.Change(a.ids["PROD"], store.KeyChange{Value: &value, Unlocked: true}, "p")
			return err
		},
		"another key": func(a *askBook) error { _, err := a.Change(a.ids["TEST"], store.KeyChange{Ask: &on}, "p"); return err },
		"deleted and made again": func(a *askBook) error {
			if err := a.Delete(a.ids["PROD"], "p"); err != nil {
				return err
			}
			_, err := a.Add(store.Key{KeyScope: repoA[0], Name: "PROD", Ask: true}, value, "p")
			return err
		},
	} {
		a := newAskBook(t)
		c := from("p1", "./deploy")
		a.want(t, "new ask", c, "PROD", "TEST")
		a.answer(t, true)
		if err := change(a); err != nil {
			t.Fatal(err)
		}
		if got := a.run(t, c, "PROD", "TEST"); got != "new ask" {
			t.Errorf("%s changed after a yes: %s, want a new ask", what, got)
		}
	}
	// A closer key of the same name is another key.
	a := newAskBook(t)
	if _, err := a.Add(store.Key{KeyScope: repoA[1], Name: "WIDE", Ask: true}, value, "p"); err != nil {
		t.Fatal(err)
	}
	c := from("p1", "./deploy")
	a.want(t, "new ask", c, "WIDE")
	a.answer(t, true)
	if _, err := a.Add(store.Key{KeyScope: repoA[0], Name: "WIDE", Ask: true}, value, "p"); err != nil {
		t.Fatal(err)
	}
	a.want(t, "new ask", c, "WIDE")
}

func TestTheMarkAndTheValueWantATouch(t *testing.T) {
	a := newAskBook(t)
	on, off, note, value := true, false, "n", store.Secret("another-value")
	prod, test := a.ids["PROD"], a.ids["TEST"]
	for what, c := range map[string]store.KeyChange{"off": {Ask: &off}, "a value": {Value: &value}, "both and a note": {Ask: &off, Value: &value, Note: &note}, "a value, marked again": {Ask: &on, Value: &value}} {
		if _, err := a.Change(prod, c, "p"); kindOf(err) != NeedsTouch {
			t.Errorf("%s without a touch: %v", what, err)
		}
		if k, _ := a.st.Key(prod); !k.Ask || k.Note != "for PROD" || k.UpdatedAt != k.CreatedAt {
			t.Fatalf("%s: a refused change changed the key: %+v", what, k)
		}
	}
	for _, c := range []store.KeyChange{{Note: &note}, {Ask: &on}} {
		if _, err := a.Change(prod, c, "p"); err != nil {
			t.Error(err)
		}
	}
	if _, err := a.Change(test, store.KeyChange{Ask: &on}, "p"); err != nil {
		t.Errorf("switching it on: %v", err)
	}
	if k, err := a.Change(prod, store.KeyChange{Ask: &off, Value: &value, Unlocked: true}, "pat"); err != nil || k.Ask {
		t.Errorf("with a touch: %+v, %v", k, err)
	}
	a.want(t, "used", from("p1", "x"), "PROD")
}

func TestTheUseLogHasEveryStep(t *testing.T) {
	a := newAskBook(t)
	c := from("p1", "./deploy", "--token="+marker+"LIVE")
	a.want(t, "new ask", c, "PROD")
	a.answer(t, true)
	a.want(t, "used", c, "PROD")
	a.want(t, "new ask", c, "PROD")
	a.answer(t, false)
	a.at = a.at.Add(deniedFor)
	a.want(t, "new ask", c, "PROD")
	a.at = a.at.Add(askFor)
	if _, _, err := a.Asks(); err != nil {
		t.Fatal(err)
	}
	uses, err := a.Uses(repoA)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for i := len(uses) - 1; i >= 0; i-- {
		if u := uses[i]; u.Name == "PROD" && u.Action != store.KeyAdded {
			said = append(said, strings.TrimSpace(u.Action+" "+u.Who+" "+u.Device))
			if u.Command != "./deploy --token=[LIVE]" || u.WorkspaceID != "ws1" {
				t.Errorf("%+v", u)
			}
		}
	}
	if want := "asked app|allowed dasha iPhone|used app|asked app|denied dasha iPhone|asked app|expired app"; strings.Join(said, "|") != want {
		t.Errorf("the log = %q", said)
	}
}

func TestASessionCannotFloodPeopleAndMustSendItsCommand(t *testing.T) {
	a := newAskBook(t)
	for i := range maxOpenAsks {
		a.want(t, "new ask", from("p1", "run", fmt.Sprint(i)), "PROD")
	}
	if got := a.run(t, from("p1", "run", "more"), "PROD"); !strings.Contains(got, "waiting for a person already") {
		t.Errorf("one ask too many: %s", got)
	}
	a.want(t, "waiting", from("p1", "run", "0"), "PROD")
	a.want(t, "new ask", from("p2", "run"), "PROD")
	if got := a.run(t, Caller{PaneID: "p3", Command: "run"}, "PROD"); !strings.Contains(got, "needs the whole command") {
		t.Errorf("no argument list: %s", got)
	}
}

func TestACommandAsAPersonReadsIt(t *testing.T) {
	values := []store.KeyValue{{Name: "A", Value: "it's one"}, {Name: "B", Value: "two words"}}
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"./deploy.sh", "--env=prod", ""}, `./deploy.sh --env=prod ''`},
		{[]string{"sh", "-c", "echo 'a'\nrm -rf x"}, "sh -c 'echo '\\''a'\\''\nrm -rf x'"},
		{[]string{"say", "it's one", "two", "words"}, "say [A] [B]"},
		{[]string{"a\u202eb", "c\u00a0d", "\x1b[2K", "\xff", "é"}, `'a\u{202e}b' 'c\u{a0}d' '\u{1b}[2K' '\xff' 'é'`},
	} {
		argv := from("p", c.argv...).Argv
		if got, cut := ShownCommand(argv, values); got != c.want || cut != 0 {
			t.Errorf("%q = %q (%d cut), want %q", c.argv, got, cut, c.want)
		}
	}
	got, cut := ShownCommand(from("p", "x", strings.Repeat("å", maxShown)).Argv, values)
	if len([]rune(got)) != maxShown || cut != 4 {
		t.Errorf("a long one: %d characters and %d cut", len([]rune(got)), cut)
	}
}
