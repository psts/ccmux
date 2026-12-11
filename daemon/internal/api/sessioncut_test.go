package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cutVector is one case of web/testdata/threadcut.json, which the page's
// tests read too (threadwindow_test.js).
type cutVector struct {
	Name   string            `json:"name"`
	Budget int               `json:"budget"`
	Before string            `json:"before"`
	Turns  []json.RawMessage `json:"turns"`
	Cut    int               `json:"cut"`
}

func cutVectors(t *testing.T) []cutVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "testdata", "threadcut.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Vectors []cutVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Vectors) < 20 {
		t.Fatalf("only %d vectors", len(f.Vectors))
	}
	return f.Vectors
}

// bodyOf is a snapshot body holding turns, beside the rest a snapshot has.
func bodyOf(t *testing.T, turns []json.RawMessage) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"boot": "b1", "seq": 9, "busy": true, "messages": turns, "todos": []string{"x"}, "info": map[string]string{"model": "m"}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func turnIDs(t *testing.T, body json.RawMessage) (ids []string, earlier int) {
	t.Helper()
	var b struct {
		Messages []struct {
			Info struct{ ID string } `json:"info"`
		} `json:"messages"`
		Earlier int `json:"earlier"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	for _, m := range b.Messages {
		ids = append(ids, m.Info.ID)
	}
	return ids, b.Earlier
}

func TestTheCutFallsWhereThePagesDoes(t *testing.T) {
	for _, v := range cutVectors(t) {
		end := len(v.Turns)
		l := newTurnList(v.Turns)
		if v.Before != "" {
			var err error
			if end, err = l.index(v.Before); err != nil || end < 0 {
				t.Fatalf("%s: %v %d", v.Name, err, end)
			}
		}
		got, err := l.tailCut(end, v.Budget)
		if err != nil || got != v.Cut {
			t.Errorf("%s: cut %d (%v), want %d", v.Name, got, err, v.Cut)
		}
	}
}

func TestACutSnapshotKeepsEverythingButTheEarlierTurns(t *testing.T) {
	for _, v := range cutVectors(t) {
		if v.Before != "" {
			continue
		}
		body := bodyOf(t, v.Turns)
		out, left, err := cutTail(body, v.Budget)
		if err != nil {
			t.Fatal(err)
		}
		ids, earlier := turnIDs(t, out)
		if earlier != v.Cut || len(ids) != len(v.Turns)-v.Cut || len(left) != v.Cut {
			t.Fatalf("%s: earlier %d, %d turns, %d left; want cut %d of %d", v.Name, earlier, len(ids), len(left), v.Cut, len(v.Turns))
		}
		if v.Cut == 0 {
			if string(out) != string(body) {
				t.Fatalf("%s: a whole conversation goes as it came", v.Name)
			}
			continue
		}
		for _, k := range []string{`"boot":"b1"`, `"seq":9`, `"busy":true`, `"todos":["x"]`, `"info":{"model":"m"}`} {
			if !strings.Contains(string(out), k) {
				t.Fatalf("%s: %s lost from %s", v.Name, k, out)
			}
		}
	}
}

func TestBeforeIsTheTurnsAboveATurnCutToTheBudget(t *testing.T) {
	var turns []json.RawMessage
	for i := 0; i < 10; i++ {
		turns = append(turns, json.RawMessage(fmt.Sprintf(`{"info":{"id":"u%d","role":"user"},"parts":[{"type":"text","text":"hi"}]}`, i)))
	}
	body := bodyOf(t, turns)
	for _, c := range []struct {
		turn    string
		ids     string
		earlier int
	}{{"u7", "u4,u5,u6", 4}, {"u2", "u0,u1", 0}, {"u0", "", 0}} {
		out, err := cutBefore(body, c.turn, 3)
		if err != nil {
			t.Fatal(err)
		}
		ids, earlier := turnIDs(t, out)
		if strings.Join(ids, ",") != c.ids || earlier != c.earlier {
			t.Errorf("before %s: %v earlier %d", c.turn, ids, earlier)
		}
	}
	if _, err := cutBefore(body, "gone", 3); err != errNoSuchTurn {
		t.Fatalf("an unknown turn: %v", err)
	}
}

func TestTruthyIsJavaScripts(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "null": false, "false": false, "0": false, "0.0": false, `""`: false, "{}": true, "[]": true, `"x"`: true, "1": true, "true": true} {
		if truthy(json.RawMessage(raw)) != want {
			t.Errorf("%q: want %v", raw, want)
		}
	}
}

func TestEventTurnIsTheTurnAMessageEventNames(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"message.updated","properties":{"info":{"id":"m1","role":"assistant"}}}`:   "m1",
		`{"type":"message.part.updated","properties":{"part":{"id":"p","messageID":"m2"}}}`: "m2",
		`{"type":"message.part.delta","properties":{"messageID":"m3","partID":"p"}}`:        "m3",
		`{"type":"session.info","properties":{"info":{"id":"m1"}}}`:                         "",
		`not json`: "",
	} {
		if got := eventTurn(json.RawMessage(raw)); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}
