package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

// fakeProc is a runner process as the relay sees it through its socket: a
// boot id, a numbered log it may have dropped the start of, and a
// conversation that holds every event up to the moment it is asked.
type fakeProc struct {
	mu        sync.Mutex
	boot      string
	protocol  int
	down      bool    // the socket does not answer
	broken    error   // the socket answers, with this error
	log       []int64 // event numbers held, in order
	seq       int64
	snapshots int
	unread    int64 // Events fails instead of handing over this number
	grew      chan struct{}
	answers   []runner.Answer
	aborts    int
	did       []string        // the page actions it took, in order
	gone      map[string]bool // cards no longer pending
	messages  string          // the conversation a snapshot holds, as JSON ("" for a stand-in)
	evData    map[int64]string
}

func newProc(boot string) *fakeProc {
	return &fakeProc{boot: boot, protocol: runner.Protocol, grew: make(chan struct{}), gone: map[string]bool{}}
}

// emit adds n events to the log.
func (p *fakeProc) emit(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < n; i++ {
		p.seq++
		p.log = append(p.log, p.seq)
	}
	close(p.grew)
	p.grew = make(chan struct{})
}

// restart is the process dying and another coming up: a new boot, an empty
// log, every open stream closed.
func (p *fakeProc) restart(boot string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boot, p.seq, p.log = boot, 0, nil
	close(p.grew)
	p.grew = make(chan struct{})
}

func (p *fakeProc) Hello(context.Context) (runner.Hello, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return runner.Hello{}, fmt.Errorf("dial: %w", syscall.ECONNREFUSED)
	}
	if p.broken != nil {
		return runner.Hello{}, p.broken
	}
	return runner.Hello{Protocol: p.protocol, Boot: p.boot, Seq: p.seq}, nil
}

func (p *fakeProc) Snapshot(context.Context) (runner.Snapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshots++
	body := fmt.Sprintf(`{"boot":%q,"seq":%d,"messages":["upto-%d"]}`, p.boot, p.seq, p.seq)
	if p.messages != "" {
		body = fmt.Sprintf(`{"boot":%q,"seq":%d,"busy":true,"messages":%s}`, p.boot, p.seq, p.messages)
	}
	return runner.Snapshot{Boot: p.boot, Seq: p.seq, Body: json.RawMessage(body)}, nil
}

// next is the events above after that the process holds, or why it cannot
// say, and what to wait on for more.
func (p *fakeProc) next(boot string, after int64) (out []int64, wait chan struct{}, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if boot != p.boot {
		return nil, nil, errStreamOver
	}
	for _, n := range p.log {
		if n > after {
			out = append(out, n)
		}
	}
	return out, p.grew, nil
}

var errStreamOver = errors.New("over")

func (p *fakeProc) dataOf(n int64) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.evData[n]
	return d, ok
}

func (p *fakeProc) Events(ctx context.Context, boot string, after int64, fn func(runner.Event) error) error {
	p.mu.Lock()
	oldest := p.seq + 1
	if len(p.log) > 0 {
		oldest = p.log[0]
	}
	bad := boot != p.boot || after > p.seq || (after > 0 && after < oldest-1) || (after == 0 && oldest > 1)
	p.mu.Unlock()
	if bad {
		return runner.ErrGap
	}
	for {
		batch, wait, err := p.next(boot, after)
		if err != nil {
			return nil // the process went away: its stream just closes
		}
		for _, n := range batch {
			if n == p.unread {
				return errors.New("bufio.Scanner: token too long")
			}
			data := fmt.Sprintf(`{"type":"e","properties":{"n":%d}}`, n)
			if d, ok := p.dataOf(n); ok {
				data = d
			}
			if err := fn(runner.Event{Seq: n, Data: json.RawMessage(data)}); err != nil {
				return err
			}
			after = n
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

func (p *fakeProc) Abort(context.Context, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return errors.New("connection refused")
	}
	p.aborts++
	return nil
}

func (p *fakeProc) SetMode(_ context.Context, mode string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return errors.New("connection refused")
	}
	if mode == "nope" {
		return fmt.Errorf("%w: not a mode to switch to: nope", runner.ErrRunnerSaidNo)
	}
	p.did = append(p.did, "mode "+mode)
	return nil
}

func (p *fakeProc) SetEffort(_ context.Context, level string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return errors.New("connection refused")
	}
	p.did = append(p.did, "effort "+level)
	return nil
}

func (p *fakeProc) SetModel(_ context.Context, model string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return errors.New("connection refused")
	}
	if model == "refuse-me" {
		return fmt.Errorf("%w: Model 'refuse-me' not found", runner.ErrRunnerSaidNo)
	}
	p.did = append(p.did, "model "+model)
	return nil
}

// SetLogins keeps what the daemon told the runner its logins are: the
// names, in the order they came.
func (p *fakeProc) SetLogins(_ context.Context, list []runner.LoginServer) (runner.LoginsSet, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return runner.LoginsSet{}, errors.New("connection refused")
	}
	names := make([]string, 0, len(list))
	for _, l := range list {
		names = append(names, l.Name+"="+l.ID)
	}
	p.did = append(p.did, "logins "+strings.Join(names, ","))
	return runner.LoginsSet{}, nil
}

func (p *fakeProc) StopTask(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.did = append(p.did, "stop "+id)
	return nil
}

func (p *fakeProc) RunShell(_ context.Context, command string) (runner.ShellResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return runner.ShellResult{}, errors.New("connection refused")
	}
	if command == "busy" {
		return runner.ShellResult{}, fmt.Errorf("%w: a shell command is still running in this session", runner.ErrRunnerSaidNo)
	}
	p.did = append(p.did, "shell "+command)
	return runner.ShellResult{Stdout: command + "\n", Code: 1}, nil
}

func (p *fakeProc) AnswerCard(_ context.Context, a runner.Answer) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return false, errors.New("connection refused")
	}
	if a.Kind != "permission" && a.Kind != "question" {
		return false, runner.ErrBadAnswer
	}
	p.answers = append(p.answers, a)
	return !p.gone[a.ID], nil
}

// streamRows is the registry behind the stream routes: one session, s1.
type streamRows struct {
	fakeRunnerRows
	mu         sync.Mutex
	closed     []string // "<card> <state>"
	kind       string   // s1's kind, "" for a person's session
	sdk        string
	llmAccount string
	rowErr     error
}

func (r *streamRows) setKind(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kind = kind
}

func (r *streamRows) setTarget(sdk, account string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sdk = sdk
	r.llmAccount = account
}

func (r *streamRows) setRowErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rowErr = err
}

func (r *streamRows) RunnerSession(id string) (*store.RunnerSession, error) {
	r.mu.Lock()
	rowErr := r.rowErr
	r.mu.Unlock()
	if rowErr != nil {
		return nil, rowErr
	}
	sess, err := r.fakeRunnerRows.RunnerSession(id)
	if sess != nil {
		r.mu.Lock()
		sess.Kind = r.kind
		if r.sdk != "" {
			sess.SDK = r.sdk
		}
		sess.LLMAccount = r.llmAccount
		r.mu.Unlock()
	}
	return sess, err
}

func (r *streamRows) SetSessionCardState(_, id, state string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = append(r.closed, id+" "+state)
	return nil
}

// streamSup says where s1 is; the test moves it.
type streamSup struct {
	*fakeRunners
	mu    sync.Mutex
	state string
}

func (s *streamSup) Liveness(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "s1" {
		return store.SessionDone, nil
	}
	return s.state, nil
}

func (s *streamSup) set(state string) {
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
}

type streamRig struct {
	t    *testing.T
	proc *fakeProc
	sup  *streamSup
	rows *streamRows
	hs   *httptest.Server
	srv  *Server
	dmu  sync.Mutex
	disk string // the conversation "on disk"; "!" fails the read
}

func (r *streamRig) setDisk(v string) {
	r.dmu.Lock()
	defer r.dmu.Unlock()
	r.disk = v
}

func newStreamRig(t *testing.T) *streamRig {
	t.Helper()
	r := &streamRig{t: t, proc: newProc("b1"), sup: &streamSup{fakeRunners: &fakeRunners{}, state: store.SessionRunning}, rows: &streamRows{}, disk: `["from-disk"]`}
	r.srv = &Server{ka: defaultKeepalive(), streamPace: 5 * time.Millisecond}
	r.srv.SetRunners(r.sup, r.rows)
	r.srv.SetRunnerDoors(RunnerDoors{
		Dial: func(string) SessionRunner { return r.proc },
		History: func(context.Context, store.RunnerSession) (json.RawMessage, error) {
			r.dmu.Lock()
			defer r.dmu.Unlock()
			if r.disk == "!" {
				return nil, errors.New("store unreadable")
			}
			return json.RawMessage(r.disk), nil
		},
	})
	r.hs = httptest.NewServer(r.srv.Handler())
	t.Cleanup(r.hs.Close)
	return r
}

// dial opens the stream as a browser standing at boot/after.
func (r *streamRig) dial(boot string, after int64) *websocket.Conn {
	r.t.Helper()
	url := "ws" + strings.TrimPrefix(r.hs.URL, "http") + fmt.Sprintf("/v1/sessions/s1/ws?boot=%s&after=%d", boot, after)
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { conn.Close() })
	return conn
}

// streamWords reads n frames and writes each as one word: "snap:<boot>@<seq>",
// "ev:<seq>" or "state:<state>".
func streamWords(t *testing.T, conn *websocket.Conn, n int) string {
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
			out = append(out, fmt.Sprintf("snap:%s@%d", f.Boot, f.Seq))
		case "event":
			out = append(out, fmt.Sprintf("ev:%d", f.Seq))
		default:
			out = append(out, "state:"+f.State)
		}
	}
	return strings.Join(out, " ")
}

func TestAFreshBrowserGetsTheConversationThenEveryEventAfterIt(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(3)
	conn := r.dial("", 0)
	if got := streamWords(t, conn, 2); got != "snap:b1@3 state:running" {
		t.Fatal(got)
	}
	r.proc.emit(2)
	if got := streamWords(t, conn, 2); got != "ev:4 ev:5" {
		t.Fatalf("events after the snapshot, once and in order: %s", got)
	}
}

func TestAReconnectGoesOnFromItsNumbers(t *testing.T) {
	// A daemon restart: the browser dials again and says where it stands.
	r := newStreamRig(t)
	r.proc.emit(5)
	conn := r.dial("b1", 3)
	if got := streamWords(t, conn, 3); got != "state:running ev:4 ev:5" {
		t.Fatalf("no snapshot for the same runner process, only what was missed: %s", got)
	}
	if r.proc.snapshots != 0 {
		t.Fatalf("%d snapshots taken for a reader that could continue", r.proc.snapshots)
	}
}

func TestARestartedRunnerStartsOverFromASnapshot(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(2)
	conn := r.dial("", 0)
	streamWords(t, conn, 2)
	r.proc.restart("b2")
	r.proc.emit(1)
	got := streamWords(t, conn, 1)
	if got != "snap:b2@1" && got != "snap:b2@0" {
		t.Fatalf("a new runner process numbers its events from 1, so the page gets its conversation whole: %s", got)
	}
	r.proc.emit(1)
	if rest := streamWords(t, conn, 1); !strings.HasPrefix(rest, "ev:") {
		t.Fatalf("then its events: %s", rest)
	}
}

func TestABrowserOnAnEarlierProcessGetsASnapshot(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(4)
	if got := streamWords(t, r.dial("b0", 900), 2); got != "snap:b1@4 state:running" {
		t.Fatal(got)
	}
}

func TestDroppedEventsAreASnapshotNotAHole(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(10)
	r.proc.mu.Lock()
	r.proc.log = r.proc.log[7:] // the runner kept only 8, 9, 10
	r.proc.mu.Unlock()
	conn := r.dial("b1", 2)
	if got := streamWords(t, conn, 2); got != "state:running snap:b1@10" {
		t.Fatalf("events 3 to 7 are gone, so the page gets the conversation whole: %s", got)
	}
	r.proc.emit(1)
	if got := streamWords(t, conn, 1); got != "ev:11" {
		t.Fatalf("then the stream goes on: %s", got)
	}
}

func TestAnEventThatCannotBeReadIsNotAskedForAgain(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(3)
	// Set before the dial: set after, the stream could read event 2 first.
	r.proc.mu.Lock()
	r.proc.unread = 2 // the very next event is one line too long
	r.proc.mu.Unlock()
	conn := r.dial("b1", 1)
	if got := streamWords(t, conn, 2); got != "state:running state:starting" {
		t.Fatalf("the failed read is said: %s", got)
	}
	if got := streamWords(t, conn, 2); got != "snap:b1@3 state:running" {
		t.Fatalf("and the next pass rebuilds from a snapshot, past the event: %s", got)
	}
}

func TestASessionWithNoRunnerIsReadFromDiskOnce(t *testing.T) {
	r := newStreamRig(t)
	r.sup.set(store.SessionAsleep)
	conn := r.dial("b1", 7) // whatever it had may be stale: the runner is gone
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var snap streamFrame
	if err := conn.ReadJSON(&snap); err != nil || snap.T != "snapshot" || snap.Boot != "" || string(snap.Data) != `{"messages":["from-disk"]}` {
		t.Fatalf("the conversation from disk, under no boot: %+v %s %v", snap, snap.Data, err)
	}
	if got := streamWords(t, conn, 1); got != "state:asleep" {
		t.Fatal(got)
	}
	// Woken: the runner's own snapshot replaces it, and events follow.
	r.proc.emit(2)
	r.sup.set(store.SessionRunning)
	if got := streamWords(t, conn, 2); got != "snap:b1@2 state:running" {
		t.Fatal(got)
	}
	// Put to sleep again: the page already has everything; disk is not read twice.
	r.sup.set(store.SessionAsleep)
	r.proc.restart("b9")
	if got := streamWords(t, conn, 1); got != "state:asleep" {
		t.Fatal(got)
	}
}

func TestAConversationDiskCannotGiveIsSaid(t *testing.T) {
	r := newStreamRig(t)
	r.disk = "!"
	r.sup.set(store.SessionAsleep)
	conn := r.dial("", 0)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var f streamFrame
	if err := conn.ReadJSON(&f); err != nil || f.T != "state" || !strings.Contains(f.Note, "store unreadable") {
		t.Fatalf("%+v %v", f, err)
	}
	// The failure stays said through many passes: had a plain "asleep"
	// followed it, it would be the next frame read here. Once the disk reads,
	// this same connection gets the conversation.
	time.Sleep(50 * time.Millisecond)
	r.setDisk(`["from-disk"]`)
	if got := streamWords(t, conn, 2); got != "snap:@0 state:asleep" {
		t.Fatal(got)
	}
}

// An ended session whose conversation cannot be read is still said to be
// done, with the reason as its note: there is no next pass to try again.
// An asleep one is not said as asleep (TestAConversationDiskCannotGiveIsSaid).
func TestAnEndedSessionsUnreadableDiskIsDoneWithTheReason(t *testing.T) {
	r := newStreamRig(t)
	r.setDisk("!")
	r.sup.set(store.SessionDone)
	conn := r.dial("", 0)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var f streamFrame
	if err := conn.ReadJSON(&f); err != nil || f.State != store.SessionDone || !strings.Contains(f.Note, "store unreadable") {
		t.Fatalf("%+v %v", f, err)
	}
}

// A runner that answers with an error is not "starting" with no word: the
// error is the note.
func TestARunnerAnsweringWithAnErrorIsSaid(t *testing.T) {
	r := newStreamRig(t)
	r.proc.broken = errors.New("runner GET /hello: HTTP 500: boom")
	conn := r.dial("", 0)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var f streamFrame
	if err := conn.ReadJSON(&f); err != nil || f.State != "starting" || !strings.Contains(f.Note, "HTTP 500: boom") {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestAnOlderRunnerIsSaidAndLeftToFinish(t *testing.T) {
	r := newStreamRig(t)
	r.proc.protocol = runner.Protocol - 1
	conn := r.dial("", 0)
	if got := streamWords(t, conn, 1); got != "state:updating" {
		t.Fatal(got)
	}
	time.Sleep(40 * time.Millisecond) // several passes
	if r.proc.snapshots != 0 {
		t.Fatal("a runner with no snapshot route must not be asked for one")
	}
	r.proc.mu.Lock()
	r.proc.protocol = runner.Protocol // restarted on this build
	r.proc.mu.Unlock()
	if got := streamWords(t, conn, 2); got != "snap:b1@0 state:running" {
		t.Fatal(got)
	}
}

func TestARunnerNotAnsweringYetIsStarting(t *testing.T) {
	r := newStreamRig(t)
	r.proc.down = true
	conn := r.dial("", 0)
	if got := streamWords(t, conn, 1); got != "state:starting" {
		t.Fatal(got)
	}
}

func TestMessagesIsTheConversationInOneRead(t *testing.T) {
	r := newStreamRig(t)
	r.proc.emit(2)
	w := callSessions(t, r.srv, "GET", "/v1/sessions/s1/messages", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"boot":"b1"`) || !strings.Contains(w.Body.String(), `"upto-2"`) {
		t.Fatalf("from the runner: %d %s", w.Code, w.Body)
	}
	r.sup.set(store.SessionAsleep)
	w = callSessions(t, r.srv, "GET", "/v1/sessions/s1/messages", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"from-disk"`) || !strings.Contains(w.Body.String(), `"state":"asleep"`) {
		t.Fatalf("from disk: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "GET", "/v1/sessions/nope/messages", ""); w.Code != http.StatusNotFound {
		t.Fatalf("no such session: %d", w.Code)
	}
}

func TestACardIsAnsweredThroughTheRunnerAndItsRowClosed(t *testing.T) {
	r := newStreamRig(t)
	r.proc.gone["late1"] = true
	post := func(card, body string) int {
		return callSessions(t, r.srv, "POST", "/v1/sessions/s1/cards/"+card, body).Code
	}
	if code := post("abcde", `{"kind":"permission","reply":"always"}`); code != http.StatusNoContent {
		t.Fatalf("taken: %d", code)
	}
	if code := post("qqqqq", `{"kind":"question","answers":[["Red"]]}`); code != http.StatusNoContent {
		t.Fatalf("a question: %d", code)
	}
	if code := post("late1", `{"kind":"permission","reply":"once"}`); code != http.StatusConflict {
		t.Fatalf("a card answered elsewhere first: %d", code)
	}
	if code := post("abcde", `{"kind":"mystery"}`); code != http.StatusBadRequest {
		t.Fatalf("not an answer: %d", code)
	}
	if got := strings.Join(r.rows.closed, ","); got != "abcde answered,qqqqq answered" {
		t.Fatalf("only a taken answer closes its row: %s", got)
	}
	if a := r.proc.answers[0]; a.ID != "abcde" || a.Reply != "always" {
		t.Fatalf("the card is named by the path: %+v", a)
	}
	r.proc.down = true
	if code := post("abcde", `{"kind":"permission","reply":"once"}`); code != http.StatusBadGateway {
		t.Fatalf("a runner that does not answer: %d", code)
	}
	if code := callSessions(t, r.srv, "POST", "/v1/sessions/nope/cards/abcde", `{}`).Code; code != http.StatusNotFound {
		t.Fatalf("no such session: %d", code)
	}
}

func TestStopReachesARunningSessionOnly(t *testing.T) {
	r := newStreamRig(t)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/abort", ""); w.Code != http.StatusNoContent || r.proc.aborts != 1 {
		t.Fatalf("stop: %d, %d aborts", w.Code, r.proc.aborts)
	}
	r.sup.set(store.SessionAsleep)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/abort", ""); w.Code != http.StatusConflict || r.proc.aborts != 1 {
		t.Fatalf("asleep, there is no turn to stop: %d", w.Code)
	}
}

func TestTheThreadRoutesAreOffWithoutDoors(t *testing.T) {
	s := &Server{}
	s.SetRunners(&fakeRunners{}, fakeRunnerRows{})
	for _, path := range []string{"GET /v1/sessions/s1/messages", "POST /v1/sessions/s1/abort", "POST /v1/sessions/s1/cards/abcde", "GET /v1/sessions/s1/ws"} {
		method, p, _ := strings.Cut(path, " ")
		if w := callSessions(t, s, method, p, "{}"); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestModeAndTaskStopReachARunningSessionsRunner(t *testing.T) {
	r := newStreamRig(t)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/mode", `{"mode":"plan"}`); w.Code != http.StatusNoContent {
		t.Fatalf("mode: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/mode", `{"mode":"nope"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not a mode to switch to: nope"`) {
		t.Fatalf("a no, in the runner's words: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/tasks/b1/stop", ""); w.Code != http.StatusNoContent {
		t.Fatalf("stop task: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(r.proc.did, []string{"mode plan", "stop b1"}) {
		t.Fatalf("what the runner was asked: %v", r.proc.did)
	}
	r.sup.set(store.SessionAsleep)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/mode", `{"mode":"plan"}`); w.Code != http.StatusConflict || len(r.proc.did) != 2 {
		t.Fatalf("asleep, there is no session to switch: %d %v", w.Code, r.proc.did)
	}
}

func TestAShellCommandRunsInARunningSessionAndAnswersItsOutput(t *testing.T) {
	r := newStreamRig(t)
	w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/shell", `{"command":"  echo hi  "}`)
	if w.Code != http.StatusOK || w.Body.String() != `{"stdout":"echo hi\n","stderr":"","code":1}`+"\n" {
		t.Fatalf("shell: %d %q", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/shell", `{"command":"busy"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "still running") {
		t.Fatalf("a no, in the runner's words: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/shell", `{"command":"   "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no command: %d", w.Code)
	}
	long := `{"command":"` + strings.Repeat("x", 8<<10+1) + `"}`
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/shell", long); w.Code != http.StatusBadRequest {
		t.Fatalf("over 8 KiB: %d", w.Code)
	}
	r.sup.set(store.SessionAsleep)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/shell", `{"command":"ls"}`); w.Code != http.StatusConflict {
		t.Fatalf("asleep: %d", w.Code)
	}
	if !slices.Equal(r.proc.did, []string{"shell echo hi"}) {
		t.Fatalf("what the runner was asked: %v", r.proc.did)
	}
}

func TestModeSaysWhenItCouldNotTell(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r := newStreamRig(t)
	r.sup.set(stateUnknown)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/mode", `{"mode":"plan"}`); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "not running") || len(r.proc.did) != 0 {
		t.Fatalf("an unread state is not \"not running\": %d %s %v", w.Code, w.Body, r.proc.did)
	}
	r.sup.set(store.SessionRunning)
	r.proc.mu.Lock()
	r.proc.down = true
	r.proc.mu.Unlock()
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/mode", `{"mode":"plan"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("a runner that is not there: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(logged.String(), "switch modes on s1: the runner did not take it: connection refused") {
		t.Fatalf("the 502 is not in the daemon's log: %q", logged.String())
	}
}
