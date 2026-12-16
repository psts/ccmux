// Package keys has the rules of the API keys sessions may use: what a key
// may be called, which levels a session reads and which of two keys of one
// name it gets, and how a value is kept out of what is written down
// (mask.go), and the keys that ask a person first (asks.go). Rows are internal/store's, routes internal/api's, and the
// command a session runs is `ccmuxd with-keys` (cmd/ccmuxd/withkeys.go).
//
// A key belongs to its level: a repo, a window, or everywhere. Nothing is
// personal. The closest level wins: a repo's key stands in for its window's
// of the same name, and that for the one everywhere.
package keys

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/store"
)

// Problem is a request the rules refuse, in words for whoever asked. It
// never holds a value.
type Problem struct {
	Kind int
	Msg  string
}

// The kinds of a Problem.
const (
	Invalid = iota + 1
	Missing
	Conflict
	// Denied is a person's no.
	Denied
	// NeedsTouch is a change that wants a person with their passkey.
	NeedsTouch
)

func (p *Problem) Error() string { return p.Msg }

func invalid(format string, args ...any) error {
	return &Problem{Kind: Invalid, Msg: fmt.Sprintf(format, args...)}
}

const (
	maxName = 64
	maxNote = 80
	// maxValue is far over any key, and under what Linux takes as one
	// environment variable (128 KiB).
	maxValue = 64 << 10
	// maxUses is how many rows of a use log are read at once.
	maxUses = 200
	// usesKept is how long what was done with a key is remembered.
	usesKept = 90 * 24 * time.Hour
)

var nameShape = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckName refuses what is no environment variable's name, and the names
// that change what runs instead of what it knows (agent.DeniedEnvKey).
func CheckName(name string) error {
	switch {
	case name == "":
		return invalid("give the key a name")
	case !nameShape.MatchString(name):
		return invalid("a key's name has only letters, numbers and _, and does not start with a number")
	case len(name) > maxName:
		return invalid("a key's name has at most %d characters", maxName)
	case agent.DeniedEnvKey(name):
		return invalid("%s cannot be a key's name: it changes which programs run, or is ccmux's own", name)
	}
	return nil
}

// CheckNote is a note as it is kept: one line, without the space around it.
func CheckNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if strings.ContainsFunc(note, func(r rune) bool { return unicode.IsControl(r) || r == ' ' || r == ' ' }) {
		return "", invalid("the note is one line")
	}
	if len([]rune(note)) > maxNote {
		return "", invalid("the note has at most %d characters", maxNote)
	}
	return note, nil
}

// CheckValue refuses a value no program could be given.
func CheckValue(v store.Secret) error {
	switch {
	case strings.TrimSpace(string(v)) == "":
		return invalid("the value is empty")
	case len(v) > maxValue:
		return invalid("the value is over %d KB", maxValue>>10)
	case strings.ContainsRune(string(v), 0):
		return invalid("the value holds a null byte, which no program can be given")
	}
	return nil
}

// Scopes are the levels a session reads, closest first. repo is its repo's
// main folder, "" for a session with no repo of its own (a role agent);
// window is its window's id, "" outside any.
func Scopes(repo, window string) []store.KeyScope {
	var out []store.KeyScope
	if repo != "" {
		out = append(out, store.KeyScope{Scope: store.KeyRepo, ScopeID: repo})
	}
	if window != "" {
		out = append(out, store.KeyScope{Scope: store.KeyWindow, ScopeID: window})
	}
	return append(out, store.KeyScope{Scope: store.KeyGlobal})
}

// Entry is a key as a list shows it. ReplacedBy is the closer level that
// has its own key of this name, "" when this one is the key used.
type Entry struct {
	store.Key
	ReplacedBy string `json:"replacedBy,omitempty"`
}

// rank is how far a level is from the session: lower wins.
var rank = map[string]int{store.KeyRepo: 0, store.KeyWindow: 1, store.KeyGlobal: 2}

// entries marks in a list of keys (of one session's levels) the ones a
// closer level replaces.
func entries(list []store.Key) []Entry {
	closest := map[string]string{}
	for _, k := range list {
		if at, ok := closest[k.Name]; !ok || rank[k.Scope] < rank[at] {
			closest[k.Name] = k.Scope
		}
	}
	out := make([]Entry, 0, len(list))
	for _, k := range list {
		e := Entry{Key: k}
		if at := closest[k.Name]; at != k.Scope {
			e.ReplacedBy = at
		}
		out = append(out, e)
	}
	return out
}

// Store is where the keys are kept (store.SQLite).
type Store interface {
	Keys(scopes []store.KeyScope) ([]store.Key, error)
	Key(id int64) (*store.Key, error)
	AddKey(k store.Key, value store.Secret, use store.KeyUse) (int64, error)
	ChangeKey(id int64, c store.KeyChange, use store.KeyUse) error
	DeleteKey(id int64, use store.KeyUse) error
	UseKeys(list []store.Key, yes *store.Approval, use store.KeyUse) ([]store.KeyValue, error)
	RevealKey(id int64, use store.KeyUse) (store.Secret, error)
	KeyValues() ([]store.KeyValue, error)
	KeyUses(scopes []store.KeyScope, limit int) ([]store.KeyUse, error)
	DropKeyUses(before int64) error
	FindOrAddKeyAsk(a store.KeyAsk, deniedAfter int64, maxOpen int) (store.KeyAsk, bool, error)
	AnswerKeyAsk(id int64, state string, use store.KeyUse) (store.KeyAsk, bool, error)
	OpenKeyAsks() ([]store.KeyAsk, error)
	ExpireKeyAsks(openBefore, allowedBefore, at int64) (int, error)
}

// Book is the keys with their rules.
type Book struct {
	Store Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (b *Book) now() int64 {
	if b.Now != nil {
		return b.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// forget drops the use rows that are too old. A failure is logged only: it
// must not stop what was asked.
func (b *Book) forget() {
	if err := b.Store.DropKeyUses(b.now() - usesKept.Milliseconds()); err != nil {
		log.Printf("keys: the old rows of the use log were not removed: %v", err)
	}
}

// List is every key of these levels, the replaced ones marked.
func (b *Book) List(scopes []store.KeyScope) ([]Entry, error) {
	list, err := b.Store.Keys(scopes)
	if err != nil {
		return nil, err
	}
	return entries(list), nil
}

// Usable is the keys a session on these levels gets, by name: the closest
// of each name, and none a session may not be given.
func (b *Book) Usable(scopes []store.KeyScope) ([]store.Key, error) {
	list, err := b.List(scopes)
	if err != nil {
		return nil, err
	}
	out := []store.Key{}
	for _, e := range list {
		if e.ReplacedBy == "" && CheckName(e.Name) == nil {
			out = append(out, e.Key)
		}
	}
	return out, nil
}

// Add saves a new key, by who: its level, name, note and whether it asks a
// person first are in k.
func (b *Book) Add(k store.Key, value store.Secret, who string) (*store.Key, error) {
	k.Name = strings.TrimSpace(k.Name)
	if err := CheckName(k.Name); err != nil {
		return nil, err
	}
	var err error
	if k.Note, err = CheckNote(k.Note); err != nil {
		return nil, err
	}
	if err := CheckValue(value); err != nil {
		return nil, err
	}
	k.CreatedAt = b.now()
	k.UpdatedAt = k.CreatedAt
	k.ID, err = b.Store.AddKey(k, value, store.KeyUse{Name: k.Name, KeyScope: k.KeyScope, At: k.CreatedAt, Action: store.KeyAdded, Who: who})
	if errors.Is(err, store.ErrKeyTaken) {
		return nil, &Problem{Kind: Conflict, Msg: k.Name + " is already there. Use Edit to change it."}
	}
	if err != nil {
		return nil, err
	}
	b.forget()
	return &k, nil
}

// checkChange refuses a change that cannot be, and tidies its note.
func checkChange(c *store.KeyChange) error {
	if c.Note == nil && c.Value == nil && c.Ask == nil {
		return invalid("nothing to change: give a note, a value or whether it asks first")
	}
	if c.Note != nil {
		kept, err := CheckNote(*c.Note)
		if err != nil {
			return err
		}
		c.Note = &kept
	}
	if c.Value != nil {
		return CheckValue(*c.Value)
	}
	return nil
}

// Change replaces parts of a key; nil leaves one as it is. Any change ends
// the asks and approvals the key is part of. A key that asks a person first
// keeps its mark and its value unless c is Unlocked (NeedsTouch).
func (b *Book) Change(id int64, c store.KeyChange, who string) (*store.Key, error) {
	k, err := b.get(id)
	if err != nil {
		return nil, err
	}
	if err := checkChange(&c); err != nil {
		return nil, err
	}
	if c.Note != nil {
		k.Note = *c.Note
	}
	if c.Ask != nil {
		k.Ask = *c.Ask
	}
	k.UpdatedAt = b.now()
	err = b.Store.ChangeKey(id, c, store.KeyUse{Name: k.Name, KeyScope: k.KeyScope, At: k.UpdatedAt, Action: store.KeyChanged, Who: who})
	if errors.Is(err, store.ErrKeyAsks) {
		return nil, &Problem{Kind: NeedsTouch, Msg: k.Name + ` is marked "Ask me first": use your passkey to replace its value or to switch that off`}
	}
	return k, err
}

// Delete removes a key. What was done with it stays in the use log.
func (b *Book) Delete(id int64, who string) error {
	k, err := b.get(id)
	if err != nil {
		return err
	}
	return b.Store.DeleteKey(id, store.KeyUse{Name: k.Name, KeyScope: k.KeyScope, At: b.now(), Action: store.KeyDeleted, Who: who})
}

func (b *Book) get(id int64) (*store.Key, error) {
	k, err := b.Store.Key(id)
	if err == nil && k == nil {
		return nil, &Problem{Kind: Missing, Msg: "that key is gone"}
	}
	return k, err
}

// Uses is what was done with the keys of these levels, newest first.
func (b *Book) Uses(scopes []store.KeyScope) ([]store.KeyUse, error) {
	b.forget()
	return b.Store.KeyUses(scopes, maxUses)
}

// Reveal hands a person one key's value and records it. how is what they do
// with it, "copy" or "show"; who is their login and device what they hold.
// Whether they may is the caller's to check (api/passkeys.go).
func (b *Book) Reveal(id int64, how, who, device string) (store.Secret, error) {
	action, ok := map[string]string{"copy": store.KeyCopied, "show": store.KeyShown}[how]
	if !ok {
		return "", invalid(`say what it is for: "copy" or "show"`)
	}
	k, err := b.get(id)
	if err != nil {
		return "", err
	}
	b.forget()
	return b.Store.RevealKey(id, store.KeyUse{Name: k.Name, KeyScope: k.KeyScope, At: b.now(), Action: action, Who: who, Device: device})
}

// Caller is the session that uses a key, as the use log names it, and what
// it runs with it. Argv is the whole command; nil when it was not sent, and
// then Command is all that is known of it.
type Caller struct {
	Who, WorkspaceID, PaneID, SessionID, Command string
	Argv                                         [][]byte
}

// Use hands a session the values of the keys it names, all of them or
// none, and records one use of each. The command is recorded with every
// stored value taken out of it. When one of the keys asks a person first
// there are no values without a yes: the error is then a *Waiting, or the
// Problem that a person said no.
func (b *Book) Use(scopes []store.KeyScope, names []string, c Caller) ([]store.KeyValue, error) {
	for range 3 {
		got, err := b.use(scopes, names, c)
		// Another run took the approval, or a key was marked, just now.
		if !errors.Is(err, store.ErrAskTaken) && !errors.Is(err, store.ErrKeyAsks) {
			return got, err
		}
	}
	return nil, &Problem{Kind: Conflict, Msg: "the keys are being changed or used by another command: try again"}
}

func (b *Book) use(scopes []store.KeyScope, names []string, c Caller) ([]store.KeyValue, error) {
	usable, err := b.Usable(scopes)
	if err != nil {
		return nil, err
	}
	picked, err := pick(usable, names)
	if err != nil {
		return nil, err
	}
	all, err := b.Store.KeyValues()
	if err != nil {
		return nil, err
	}
	b.forget()
	var yes *store.Approval
	if asksFirst(picked) {
		if yes, err = b.approval(picked, c, all); err != nil {
			return nil, err
		}
	}
	return b.Store.UseKeys(picked, yes, store.KeyUse{At: b.now(), Who: c.Who, WorkspaceID: c.WorkspaceID, Command: LoggedCommand(c.Command, all)})
}

// pick is the named keys out of the usable ones, each once. Names that are
// not there are all said at once, and nothing is said of where else a key
// of that name might be.
func pick(usable []store.Key, names []string) ([]store.Key, error) {
	byName := map[string]store.Key{}
	for _, k := range usable {
		byName[k.Name] = k
	}
	var out []store.Key
	var unknown []string
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if err := CheckName(name); err != nil {
			return nil, err
		}
		if k, ok := byName[name]; ok {
			out = append(out, k)
		} else {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return nil, &Problem{Kind: Missing, Msg: "this session has no key named " + strings.Join(unknown, ", ")}
	}
	return out, nil
}
