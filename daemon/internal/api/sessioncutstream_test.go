package api

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"ccmux.dev/ccmuxd/internal/store"
)

// prompts is n prompts u0.. as a snapshot's messages, one part each.
func prompts(n int) string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf(`{"info":{"id":"u%d","role":"user"},"parts":[{"id":"u%d.0","type":"text","text":"said %d"}]}`, i, i, i))
	}
	return "[" + strings.Join(out, ",") + "]"
}

// dialWith opens the stream with the query q.
func (r *streamRig) dialWith(q string) *websocket.Conn {
	r.t.Helper()
	url := "ws" + strings.TrimPrefix(r.hs.URL, "http") + "/v1/sessions/s1/ws?" + q
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { conn.Close() })
	return conn
}

// cutFrames reads n frames and writes
// each as a word: "snap:<turn ids>/<earlier>", "ev:<seq>[old]", "state:<state>".
func cutFrames(t *testing.T, conn *websocket.Conn, n int) []string {
	t.Helper()
	var out []string
	for len(out) < n {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var f streamFrame
		if err := conn.ReadJSON(&f); err != nil {
			t.Fatalf("after %v: %v", out, err)
		}
		switch f.T {
		case "snapshot":
			ids, earlier := turnIDs(t, f.Data)
			out = append(out, fmt.Sprintf("snap:%s/%d", strings.Join(ids, ","), earlier))
		case "event":
			w := fmt.Sprintf("ev:%d", f.Seq)
			if f.Old {
				w += "old"
			}
			out = append(out, w)
		default:
			out = append(out, "state:"+f.State)
		}
	}
	return out
}

func partOf(turn string) string {
	return fmt.Sprintf(`{"type":"message.part.updated","properties":{"part":{"id":"%s.9","messageID":"%s","type":"text","text":"x"}}}`, turn, turn)
}

func TestATailSnapshotHoldsTheNewestPartsAndMarksEventsAboveIt(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	r.proc.evData = map[int64]string{1: partOf("u2"), 2: `{"type":"message.updated","properties":{"info":{"id":"a1","role":"assistant"}}}`, 3: partOf("u8")}
	conn := r.dialWith("boot=&after=0&tail=3")
	got := cutFrames(t, conn, 2)
	if strings.Join(got, " ") != "snap:u7,u8,u9/7 state:running" {
		t.Fatal(got)
	}
	r.proc.emit(3)
	if got := strings.Join(cutFrames(t, conn, 3), " "); got != "ev:1old ev:2 ev:3" {
		t.Fatal(got)
	}
}

func TestWithoutTailTheSnapshotIsWhole(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	r.proc.evData = map[int64]string{1: partOf("u2")}
	conn := r.dialWith("boot=&after=0")
	if got := cutFrames(t, conn, 1)[0]; got != "snap:u0,u1,u2,u3,u4,u5,u6,u7,u8,u9/0" {
		t.Fatal(got)
	}
	cutFrames(t, conn, 1) // running
	r.proc.emit(1)
	if got := cutFrames(t, conn, 1)[0]; got != "ev:1" {
		t.Fatal(got)
	}
}

func TestAPageDialingAgainWithACutStillHearsWhichTurnsItLacks(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	r.proc.evData = map[int64]string{2: partOf("u2"), 3: partOf("u7")}
	r.proc.emit(1)
	conn := r.dialWith("boot=b1&after=1&tail=3&from=u7")
	if got := cutFrames(t, conn, 1)[0]; got != "state:running" {
		t.Fatalf("no snapshot for a page on this process: %s", got)
	}
	r.proc.emit(2)
	if got := strings.Join(cutFrames(t, conn, 2), " "); got != "ev:2old ev:3" {
		t.Fatal(got)
	}
	// A page whose oldest turn is gone is sent a fresh cut.
	conn = r.dialWith("boot=b1&after=3&tail=3&from=gone")
	if got := cutFrames(t, conn, 1)[0]; got != "snap:u7,u8,u9/7" {
		t.Fatal(got)
	}
}

func TestASnapshotFromDiskIsCutToo(t *testing.T) {
	r := newStreamRig(t)
	r.sup.set(store.SessionAsleep)
	r.setDisk(prompts(10))
	conn := r.dialWith("boot=&after=0&tail=4")
	if got := strings.Join(cutFrames(t, conn, 2), " "); got != "snap:u6,u7,u8,u9/6 state:asleep" {
		t.Fatal(got)
	}
}

func TestMessagesTakesTheTailToo(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	w := callSessions(t, r.srv, "GET", "/v1/sessions/s1/messages?tail=2", "")
	var f streamFrame
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if ids, earlier := turnIDs(t, f.Data); strings.Join(ids, ",") != "u8,u9" || earlier != 8 {
		t.Fatal(ids, earlier)
	}
	w = callSessions(t, r.srv, "GET", "/v1/sessions/s1/messages", "")
	if !strings.Contains(w.Body.String(), `"u0"`) || strings.Contains(w.Body.String(), "earlier") {
		t.Fatalf("whole by default: %s", w.Body)
	}
}

func TestBeforeReadsTheTurnsAboveATurn(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	r.proc.emit(4)
	get := func(q string) (int, streamFrame) {
		w := callSessions(t, r.srv, "GET", "/v1/sessions/s1/messages/before?"+q, "")
		var f streamFrame
		_ = json.Unmarshal(w.Body.Bytes(), &f)
		return w.Code, f
	}
	code, f := get("turn=u7&parts=3")
	ids, earlier := turnIDs(t, f.Data)
	if code != 200 || f.T != "before" || f.Boot != "b1" || f.Seq != 4 || strings.Join(ids, ",") != "u4,u5,u6" || earlier != 4 {
		t.Fatalf("the middle: %d %+v %v %d", code, f, ids, earlier)
	}
	if _, f = get("turn=u2&parts=3"); true {
		if ids, earlier := turnIDs(t, f.Data); strings.Join(ids, ",") != "u0,u1" || earlier != 0 {
			t.Fatalf("the top: %v %d", ids, earlier)
		}
	}
	if code, _ := get("turn=gone&parts=3"); code != http.StatusConflict {
		t.Fatalf("an unknown turn: %d", code)
	}
	if code, _ := get("turn=u7"); code != http.StatusBadRequest {
		t.Fatalf("no budget: %d", code)
	}
	r.sup.set(store.SessionAsleep)
	r.setDisk(prompts(6))
	code, f = get("turn=u5&parts=2")
	if ids, earlier := turnIDs(t, f.Data); code != 200 || f.Boot != "" || strings.Join(ids, ",") != "u3,u4" || earlier != 3 {
		t.Fatalf("from disk: %d %v %d", code, ids, earlier)
	}
}

func TestTheSessionStreamIsCompressedWhenTheBrowserOffers(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(2)
	url := "ws" + strings.TrimPrefix(r.hs.URL, "http") + "/v1/sessions/s1/ws?boot=&after=0"
	d := websocket.Dialer{EnableCompression: true}
	conn, resp, err := d.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if ext := resp.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(ext, "permessage-deflate") {
		t.Fatalf("not compressed: %q", ext)
	}
	if got := strings.Join(cutFrames(t, conn, 2), " "); got != "snap:u0,u1/0 state:running" {
		t.Fatal(got)
	}
}

func TestBeforeIsZippedForAClientThatTakesIt(t *testing.T) {
	r := newStreamRig(t)
	r.proc.messages = prompts(10)
	req := httptest.NewRequest("GET", "/v1/sessions/s1/messages/before?turn=u7&parts=3", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	w := httptest.NewRecorder()
	r.srv.Handler().ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	var f streamFrame
	if err := json.NewDecoder(zr).Decode(&f); err != nil {
		t.Fatal(err)
	}
	if ids, earlier := turnIDs(t, f.Data); strings.Join(ids, ",") != "u4,u5,u6" || earlier != 4 {
		t.Fatal(ids, earlier)
	}
}
