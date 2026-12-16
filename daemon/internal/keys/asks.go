package keys

// "Ask me first": a key with this mark is handed out only after a person
// allowed it. The session's run makes an ask and waits for it; a person
// allows or denies it on the page (api/keyasks.go).
//
// One approval is for one session, these keys and this exact command, once.
// The command is known by a hash over its whole argument list, not by the
// text a person is shown, which may be cut. What that does not cover: a
// person approves a command line, and nothing behind it. A script or a
// program the command names can be changed between the ask and the run, and
// so can the folder it runs in, its environment and its standard input.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// askFor is how long an ask waits for a person.
	askFor = time.Hour
	// allowedFor is how long an approval waits for its one run.
	allowedFor = 15 * time.Minute
	// deniedFor is how long the same command does not ask again after a no.
	deniedFor = 10 * time.Minute
	// maxOpenAsks is how many asks one session may have open: each is a push
	// to people's phones.
	maxOpenAsks = 5
	// maxShown is how much of a command a person is shown.
	maxShown = 2000
)

// Waiting is the answer to a run whose keys need a person's yes that is not
// there yet. New says this run made the ask, so people are to be told.
type Waiting struct {
	Ask store.KeyAsk
	New bool
}

func (w *Waiting) Error() string { return "a person has not answered yet" }

// asksFirst says whether any of these keys asks a person first.
func asksFirst(list []store.Key) bool {
	for _, k := range list {
		if k.Ask {
			return true
		}
	}
	return false
}

// approval finds the yes for a run of these keys. Without one it is a
// *Waiting, or the Problem that a person said no.
func (b *Book) approval(list []store.Key, c Caller, all []store.KeyValue) (*store.Approval, error) {
	if len(c.Argv) == 0 {
		return nil, invalid("a key here asks a person first, and that needs the whole command. This one is too long to send, or this ccmuxd is older than the daemon")
	}
	if _, err := b.endOldAsks(); err != nil {
		return nil, err
	}
	a := store.KeyAsk{PaneID: c.PaneID, SessionID: c.SessionID, WorkspaceID: c.WorkspaceID, Who: c.Who, CommandHash: hashCommand(c.Argv), Logged: LoggedCommand(c.Command, all), CreatedAt: b.now()}
	a.Command, a.Cut = ShownCommand(c.Argv, all)
	for _, k := range list {
		a.Keys = append(a.Keys, store.AskedKey{ID: k.ID, KeyScope: k.KeyScope, Name: k.Name, Note: k.Note, Ask: k.Ask})
	}
	got, fresh, err := b.Store.FindOrAddKeyAsk(a, b.now()-deniedFor.Milliseconds(), maxOpenAsks)
	switch {
	case errors.Is(err, store.ErrManyAsks):
		return nil, &Problem{Kind: Conflict, Msg: fmt.Sprintf("%d commands of this session are waiting for a person already. Wait for an answer before you ask for more", maxOpenAsks)}
	case err != nil:
		return nil, err
	case got.State == store.AskDenied:
		return nil, &Problem{Kind: Denied, Msg: "a person denied this. Do not try again unless the person says so"}
	case got.State == store.AskAllowed:
		return &store.Approval{AskID: got.ID, After: b.now() - allowedFor.Milliseconds()}, nil
	}
	return nil, &Waiting{Ask: got, New: fresh}
}

// endOldAsks ends what waited too long, and says whether anything did.
func (b *Book) endOldAsks() (bool, error) {
	now := b.now()
	n, err := b.Store.ExpireKeyAsks(now-askFor.Milliseconds(), now-allowedFor.Milliseconds(), now)
	return n > 0, err
}

// Asks is every ask that waits for a person, and whether any has just run
// out.
func (b *Book) Asks() (list []store.KeyAsk, ended bool, err error) {
	if ended, err = b.endOldAsks(); err != nil {
		return nil, false, err
	}
	list, err = b.Store.OpenKeyAsks()
	return list, ended, err
}

// AskEnds is when an open ask runs out, in unix milliseconds.
func AskEnds(a store.KeyAsk) int64 { return a.CreatedAt + askFor.Milliseconds() }

// Answer is a person's yes or no to an ask. The first answer counts. Who may
// answer is the caller's to check.
func (b *Book) Answer(id int64, allow bool, who, device string) (store.KeyAsk, error) {
	if _, err := b.endOldAsks(); err != nil {
		return store.KeyAsk{}, err
	}
	state, action := store.AskDenied, store.KeyDenied
	if allow {
		state, action = store.AskAllowed, store.KeyAllowed
	}
	a, answered, err := b.Store.AnswerKeyAsk(id, state, store.KeyUse{At: b.now(), Action: action, Who: who, Device: device})
	if err != nil {
		return a, err
	}
	if !answered {
		return a, &Problem{Kind: Conflict, Msg: alreadySaid(a)}
	}
	return a, nil
}

// alreadySaid is why an ask can no longer be answered.
func alreadySaid(a store.KeyAsk) string {
	if a.AnsweredBy == "" {
		return "this ask is over: nobody answered in time, or the key was changed"
	}
	word := "allowed"
	if a.State == store.AskDenied {
		word = "denied"
	}
	return a.AnsweredBy + " has answered this already: " + word
}

// hashCommand stands for exactly this argument list: each argument goes in
// with its length, so "a b" and "a", "b" differ. It is the command line a
// person approves and no more: a file it names (a script) can be changed
// between the ask and the run, as can the folder, the environment and stdin.
// And the list is the caller's word: a program that calls the route with the
// pane's token, instead of with-keys, can name one command and do another.
func hashCommand(argv [][]byte) string {
	h := sha256.New()
	for _, a := range argv {
		_ = binary.Write(h, binary.BigEndian, uint64(len(a))) // a hash takes every write
		h.Write(a)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ShownCommand is a command as a person reads it before they allow it: each
// argument quoted where the shell would need it, every stored value replaced
// by its name, and nothing in it that a screen hides or reorders. cut is how
// many characters at its end are left out.
func ShownCommand(argv [][]byte, values []store.KeyValue) (text string, cut int) {
	words := make([]string, 0, len(argv))
	for _, a := range argv {
		words = append(words, quoted(withoutValues(string(a), values))) // masked first: quoting could split a value
	}
	line := []rune(visible(withoutValues(strings.Join(words, " "), values))) // and again: a value may be over two arguments
	if len(line) > maxShown {
		line, cut = line[:maxShown], len(line)-maxShown
	}
	return string(line), cut
}

// quoted is one argument as it would be typed. The brackets are those of a
// replaced value.
func quoted(arg string) string {
	plain := func(r rune) bool {
		return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) || strings.ContainsRune("-_./:=,@%+[]", r)
	}
	if arg != "" && !strings.ContainsFunc(arg, func(r rune) bool { return !plain(r) }) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// visible writes out, as an escape, every character that has no look of its
// own but the space, the tab and the line break: control characters, the
// ones that turn text around, spaces that are not one, and broken bytes.
func visible(text string) string {
	var b strings.Builder
	for i, r := range text {
		_, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, text[i])
		case r == ' ' || r == '\t' || r == '\n' || unicode.IsPrint(r):
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, `\u{%x}`, r)
		}
	}
	return b.String()
}
