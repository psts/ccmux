package runner

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The page's mode switch and task stop reach the runner's own routes, and
// only the runner's worded "no" reads as a refusal.
func TestModeAndTaskStopReachTheRunnerAndOnlyItsNoIsARefusal(t *testing.T) {
	r := newRig(t)
	sess, _ := r.sup.Create(NewSession{Cwd: "/r/app"})
	r.reconcile()
	fr := r.run[sess.ID]
	c := r.sup.Runner(sess.ID)
	ctx := context.Background()
	if err := c.SetMode(ctx, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetModel(ctx, "haiku"); err != nil {
		t.Fatal(err)
	}
	if err := c.StopTask(ctx, "b 1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{`/mode {"mode":"plan"}`, `/model {"model":"haiku"}`, "/task/b 1/stop {}"}; !slices.Equal(fr.actions, want) {
		t.Fatalf("what the runner was sent: %q", fr.actions)
	}
	fr.actionCode, fr.actionSaid = http.StatusConflict, "not a mode to switch to: x"
	if err := c.SetMode(ctx, "x"); !errors.Is(err, ErrRunnerSaidNo) || !strings.HasSuffix(err.Error(), ": not a mode to switch to: x") {
		t.Fatalf("a no, in the runner's words: %v", err)
	}
	fr.actionCode, fr.actionSaid = http.StatusConflict, "Model 'bad' not found"
	if err := c.SetModel(ctx, "bad"); !errors.Is(err, ErrRunnerSaidNo) || !strings.HasSuffix(err.Error(), ": Model 'bad' not found") {
		t.Fatalf("a refused model, in the runner's words: %v", err)
	}
	fr.actionCode, fr.actionSaid = http.StatusInternalServerError, "Claude Code exited"
	if err := c.StopTask(ctx, "b1"); err == nil || errors.Is(err, ErrRunnerSaidNo) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("a failure is not a refusal: %v", err)
	}
	fr.actionCode, fr.actionSaid = http.StatusConflict, ""
	if err := c.StopTask(ctx, "b1"); err == nil || errors.Is(err, ErrRunnerSaidNo) {
		t.Fatalf("a 409 with no words is not read as the runner's no: %v", err)
	}
}

// A shell command reaches the runner with its words and answers what ran;
// the runner's no is a refusal, and so is a runner from before the route.
func TestAShellCommandAnswersItsOutputAndAnOldRunnerSaysWhy(t *testing.T) {
	r := newRig(t)
	sess, _ := r.sup.Create(NewSession{Cwd: "/r/app"})
	r.reconcile()
	fr := r.run[sess.ID]
	c := r.sup.Runner(sess.ID)
	ctx := context.Background()
	fr.actionOut = `{"stdout":"hi\n","stderr":"","code":2}`
	got, err := c.RunShell(ctx, "echo hi")
	if err != nil || got != (ShellResult{Stdout: "hi\n", Code: 2}) {
		t.Fatalf("what ran: %+v %v", got, err)
	}
	if want := []string{`/shell {"command":"echo hi"}`}; !slices.Equal(fr.actions, want) {
		t.Fatalf("what the runner was sent: %q", fr.actions)
	}
	fr.actionCode, fr.actionSaid = http.StatusConflict, "a shell command is still running in this session"
	if _, err := c.RunShell(ctx, "ls"); !errors.Is(err, ErrRunnerSaidNo) || !strings.HasSuffix(err.Error(), ": a shell command is still running in this session") {
		t.Fatalf("a no, in the runner's words: %v", err)
	}
	fr.actionCode, fr.actionSaid = http.StatusNotFound, "no such route"
	if _, err := c.RunShell(ctx, "ls"); !errors.Is(err, ErrRunnerSaidNo) || !strings.Contains(err.Error(), "restart the session") {
		t.Fatalf("an older runner is said as such: %v", err)
	}
}

// The logins a session holds reach the runner as the whole list, an empty
// one included, and what the runner made of them comes back.
func TestTheSessionsLoginsReachTheRunnerAsTheWholeList(t *testing.T) {
	r := newRig(t)
	sess, _ := r.sup.Create(NewSession{Cwd: "/r/app"})
	r.reconcile()
	fr := r.run[sess.ID]
	c := r.sup.Runner(sess.ID)
	ctx := context.Background()
	fr.actionOut = `{"added":["login-tree"],"removed":[],"errors":{"login-shop":"refused"}}`
	got, err := c.SetLogins(ctx, []LoginServer{{Name: "tree", ID: "tree-1a2b"}, {Name: "shop", ID: "shop-3c4d"}})
	if err != nil || !slices.Equal(got.Added, []string{"login-tree"}) || got.Errors["login-shop"] != "refused" {
		t.Fatalf("what the runner made of them: %+v %v", got, err)
	}
	if _, err := c.SetLogins(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{`/logins {"logins":[{"name":"tree","id":"tree-1a2b"},{"name":"shop","id":"shop-3c4d"}]}`, `/logins {"logins":[]}`}; !slices.Equal(fr.actions, want) {
		t.Fatalf("what the runner was sent: %q", fr.actions)
	}
	fr.actionCode, fr.actionSaid = http.StatusNotFound, "no such route"
	if _, err := c.SetLogins(ctx, nil); err == nil {
		t.Fatalf("an older runner took the logins")
	}
}
