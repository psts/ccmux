package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// The cut of a long conversation the thread page asks for (task #333). A
// session's snapshot holds its whole conversation (one Antigravity session
// was 13.6 MB), and the page draws only its newest few hundred parts, so it
// asks for a tail (?tail=<parts>) and reads older parts when the reader
// scrolls up (GET .../messages/before). The runners send the whole
// conversation as before: the daemon cuts what it relays.
//
// The rule is the page's own (web/threadwindow.js backBy, firstSaid, safe,
// cutAt): walk back from the end until the part budget is reached (a turn
// with no parts counts 1), then back to the nearest turn the conversation
// can be cut before, so no run of tool calls is split from its start. No
// such turn: all of it. web/testdata/threadcut.json holds conversations and
// the cut each must get, read by the tests on both sides.

// cutTurn is what the cut reads of one turn.
type cutTurn struct {
	Info struct {
		ID    string          `json:"id"`
		Role  string          `json:"role"`
		Error json.RawMessage `json:"error"`
	} `json:"info"`
	Parts []struct {
		Type string          `json:"type"`
		Text json.RawMessage `json:"text"`
	} `json:"parts"`
}

// truthy is a JSON value as JavaScript's if() takes it: absent, null,
// false, 0 and "" are not set; anything else ({} and [] too) is.
func truthy(raw json.RawMessage) bool {
	switch s := string(raw); s {
	case "", "null", "false", `""`:
		return false
	default:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f != 0
		}
		return true
	}
}

// size is what a turn counts for: its parts, and 1 for a turn with none.
func (t *cutTurn) size() int { return max(1, len(t.Parts)) }

// safe says the conversation can be cut just before this turn: it is a
// prompt or a note, or the first thing it makes is words (a text part
// before any tool call), or it makes nothing but carries a failure.
func (t *cutTurn) safe() bool {
	if t.Info.Role == "user" || t.Info.Role == "note" {
		return true
	}
	for _, p := range t.Parts {
		if p.Type == "tool" {
			return false
		}
		if p.Type == "text" && truthy(p.Text) {
			return true
		}
	}
	return truthy(t.Info.Error)
}

// turnList is a conversation's turns, each read only when the cut asks.
type turnList struct {
	raw []json.RawMessage
	dec []*cutTurn
}

func newTurnList(raw []json.RawMessage) *turnList {
	return &turnList{raw: raw, dec: make([]*cutTurn, len(raw))}
}

func (l *turnList) at(i int) (*cutTurn, error) {
	if l.dec[i] == nil {
		var t cutTurn
		if err := json.Unmarshal(l.raw[i], &t); err != nil {
			return nil, fmt.Errorf("turn %d: %w", i, err)
		}
		l.dec[i] = &t
	}
	return l.dec[i], nil
}

// tailCut is where the newest budget parts of the turns before end begin,
// moved back to a safe cut: the page's cutAt(turns, backBy(turns, end)) on
// turns[:end]. 0 is all of them.
func (l *turnList) tailCut(end, budget int) (int, error) {
	i, sum := end, 0
	for i > 0 && sum < budget {
		i--
		t, err := l.at(i)
		if err != nil {
			return 0, err
		}
		sum += t.size()
	}
	for j := min(i, end-1); j > 0; j-- {
		t, err := l.at(j)
		if err != nil {
			return 0, err
		}
		if t.safe() {
			return j, nil
		}
	}
	return 0, nil
}

// idAt is the id of turn i, read no further than its info where that
// comes first (as the runners write a turn): a long conversation's old
// turns are megabytes the cut need not read.
func (l *turnList) idAt(i int) (string, error) {
	if l.dec[i] != nil {
		return l.dec[i].Info.ID, nil
	}
	dec := json.NewDecoder(bytes.NewReader(l.raw[i]))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", fmt.Errorf("turn %d: not an object", i)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("turn %d: %w", i, err)
		}
		if key == "info" {
			var info struct {
				ID string `json:"id"`
			}
			err := dec.Decode(&info)
			return info.ID, err
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", fmt.Errorf("turn %d: %w", i, err)
		}
	}
	return "", nil
}

// index is where the turn called id is, or -1.
func (l *turnList) index(id string) (int, error) {
	for i := len(l.raw) - 1; i >= 0; i-- {
		got, err := l.idAt(i)
		if err != nil {
			return -1, err
		}
		if got == id {
			return i, nil
		}
	}
	return -1, nil
}

// ids is the set of the ids of the turns before end.
func (l *turnList) ids(end int) (map[string]bool, error) {
	out := make(map[string]bool, end)
	for i := 0; i < end; i++ {
		id, err := l.idAt(i)
		if err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, nil
}

// snapshotBody is a snapshot's body with its messages apart.
type snapshotBody struct {
	fields map[string]json.RawMessage
	turns  *turnList
}

// readSnapshotBody reads body in one pass: each field as it is, and the
// messages one turn at a time.
func readSnapshotBody(body json.RawMessage) (*snapshotBody, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("a snapshot is not an object")
	}
	b := &snapshotBody{fields: map[string]json.RawMessage{}}
	var msgs []json.RawMessage
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := tok.(string)
		if key == "messages" {
			if msgs, err = readTurns(dec); err != nil {
				return nil, fmt.Errorf("messages: %w", err)
			}
			continue
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		b.fields[key] = v
	}
	b.turns = newTurnList(msgs)
	return b, nil
}

// readTurns reads a list of turns (or null) off dec, each as it is.
func readTurns(dec *json.Decoder) ([]json.RawMessage, error) {
	tok, err := dec.Token()
	if err != nil || tok == nil {
		return nil, err
	}
	if tok != json.Delim('[') {
		return nil, fmt.Errorf("not a list")
	}
	var out []json.RawMessage
	for dec.More() {
		var m json.RawMessage
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	_, err = dec.Token() // ]
	return out, err
}

// with is the body holding turns [from, to) in place of its messages, and
// earlier saying how many turns are left out above them.
func (b *snapshotBody) with(from, to int) (json.RawMessage, error) {
	msgs, err := json.Marshal(b.turns.raw[from:to])
	if err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(b.fields)+1)
	for k, v := range b.fields {
		out[k] = v
	}
	out["messages"] = msgs
	out["earlier"] = json.RawMessage(strconv.Itoa(from))
	return json.Marshal(out)
}

// cutTail is body with only its newest budget parts (to a safe cut), and
// the ids of the turns it left out (nil when it is whole).
func cutTail(body json.RawMessage, budget int) (json.RawMessage, map[string]bool, error) {
	b, err := readSnapshotBody(body)
	if err != nil {
		return nil, nil, err
	}
	n := len(b.turns.raw)
	cut, err := b.turns.tailCut(n, budget)
	if err != nil || cut == 0 {
		return body, nil, err
	}
	left, err := b.turns.ids(cut)
	if err != nil {
		return nil, nil, err
	}
	out, err := b.with(cut, n)
	return out, left, err
}

// errNoSuchTurn is a before page asked for above a turn the conversation
// does not hold (any more): the page reads a fresh snapshot instead.
var errNoSuchTurn = fmt.Errorf("that turn is not in the conversation; read it again")

// cutBefore is body with only the turns just before the turn called id: the
// newest budget parts of them, to a safe cut, and earlier for the rest.
func cutBefore(body json.RawMessage, id string, budget int) (json.RawMessage, error) {
	b, err := readSnapshotBody(body)
	if err != nil {
		return nil, err
	}
	end, err := b.turns.index(id)
	if err != nil {
		return nil, err
	}
	if end < 0 {
		return nil, errNoSuchTurn
	}
	cut, err := b.turns.tailCut(end, budget)
	if err != nil {
		return nil, err
	}
	return b.with(cut, end)
}

// leftBefore is the ids of the turns before the turn called id, and
// whether the conversation holds it: what a page that dials again holds
// none of.
func leftBefore(body json.RawMessage, id string) (map[string]bool, bool, error) {
	b, err := readSnapshotBody(body)
	if err != nil {
		return nil, false, err
	}
	at, err := b.turns.index(id)
	if err != nil || at < 0 {
		return nil, false, err
	}
	left, err := b.turns.ids(at)
	return left, true, err
}

// eventTurn is the id of the turn an event names: message.updated's
// info.id, message.part.updated's part.messageID, message.part.delta's
// messageID. "" for an event about no turn.
func eventTurn(data json.RawMessage) string {
	var ev struct {
		Type       string `json:"type"`
		Properties struct {
			Info *struct {
				ID string `json:"id"`
			} `json:"info"`
			Part *struct {
				MessageID string `json:"messageID"`
			} `json:"part"`
			MessageID string `json:"messageID"`
		} `json:"properties"`
	}
	if json.Unmarshal(data, &ev) != nil || !strings.HasPrefix(ev.Type, "message.") {
		return ""
	}
	p := ev.Properties
	switch {
	case p.Info != nil && p.Info.ID != "":
		return p.Info.ID
	case p.Part != nil && p.Part.MessageID != "":
		return p.Part.MessageID
	}
	return p.MessageID
}
