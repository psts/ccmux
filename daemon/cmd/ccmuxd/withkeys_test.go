package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

const withKeysValue = "made-up-value-123"

// TestWithKeysProcess is not a test: it is `ccmuxd with-keys` for the tests
// below, which need a process of its own for its exit code and signals.
func TestWithKeysProcess(t *testing.T) {
	if os.Getenv("WITHKEYS_PROCESS") == "" {
		t.Skip("run by the with-keys tests")
	}
	for i, a := range os.Args {
		if a == "+" {
			_ = cmdWithKeys(os.Args[i+1:])
		}
	}
}

// keyDaemon is a daemon with the keys A and SHORT, and what it was asked.
func keyDaemon(t *testing.T) (url string, asked *[]map[string]any) {
	t.Helper()
	asked = &[]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Names []string
			Argv  [][]byte
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		*asked = append(*asked, map[string]any{"path": r.URL.Path, "auth": r.Header.Get("Authorization"), "argv": fmt.Sprintf("%q", in.Argv)})
		answer, code := map[string]any{"keys": []map[string]any{{"name": "A", "note": "For tests", "level": "repo"}, {"name": "SHORT", "level": "global", "ask": true}}}, 200
		if len(in.Names) > 0 {
			answer = map[string]any{"values": map[string]string{"A": withKeysValue, "SHORT": "abc"}}
		}
		if len(in.Names) > 0 && in.Names[0] == "NOPE" {
			answer, code = map[string]any{"error": "there is no key NOPE here"}, 404
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, asked
}

func withKeysCmd(t *testing.T, url string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestWithKeysProcess$", "+"}, args...)...)
	cmd.Env = append(os.Environ(), "WITHKEYS_PROCESS=1", "CCMUX_DAEMON_URL="+url, "CCMUX_PANE_ID=p-main", "CCMUX_PANE_TOKEN=pane-token")
	return cmd
}

func finish(t *testing.T, cmd *exec.Cmd) (code int, out, errs string) {
	t.Helper()
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), o.String(), e.String()
}

func TestWithKeysRunsTheCommandWithTheKeysAndHidesThem(t *testing.T) {
	url, asked := keyDaemon(t)
	// The value goes out in two pieces, and whole on stderr; a byte that is
	// no text passes as it is.
	script := `cat; [ "$A" = "` + withKeysValue + `" ] || exit 9; printf '%s' "${A%123}"; sleep 0.2; printf '123\377\n'; echo "err $A $SHORT" >&2; exit 7`
	cmd := withKeysCmd(t, url, "A", "SHORT", "--", "sh", "-c", script)
	cmd.Stdin = strings.NewReader("from stdin ")
	code, out, errs := finish(t, cmd)
	if code != 7 || out != "from stdin [A]\xff\n" || errs != "err [A] abc\n" {
		t.Fatalf("code %d, out %q, err %q", code, out, errs)
	}
	got := (*asked)[0]
	if got["path"] != "/v1/panes/p-main/keys" || got["auth"] != "Bearer pane-token" || got["argv"] != fmt.Sprintf("%q", []string{"sh", "-c", script}) {
		t.Fatalf("asked %v", got)
	}
}

func TestWithKeysExitCodes(t *testing.T) {
	url, asked := keyDaemon(t)
	plain := t.TempDir() + "/plain"
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		code int
		says string
		asks int
	}{
		{"fine", []string{"A", "--", "true"}, 0, "", 1},
		{"a signal ended it", []string{"A", "--", "sh", "-c", "kill -KILL $$"}, 137, "", 1},
		{"no such command", []string{"A", "--", "no-such-command-here"}, 127, "not found", 0},
		{"not a program", []string{"A", "--", plain}, 126, "permission denied", 0},
		{"unknown key", []string{"NOPE", "--", "true"}, 125, "there is no key NOPE here", 1},
		{"no --", []string{"A", "true"}, 2, "put -- between", 0},
		{"no key", []string{"--", "true"}, 2, "name at least one key", 0},
		{"no command", []string{"A", "--"}, 2, "no command after --", 0},
		{"help", []string{"-h"}, 0, `sh -c 'curl -H "Authorization: Bearer $A" URL'`, 0},
	} {
		*asked = nil
		code, out, errs := finish(t, withKeysCmd(t, url, c.args...))
		if code != c.code || out != "" || !strings.Contains(errs, c.says) || (c.says == "") != (errs == "") || len(*asked) != c.asks {
			t.Errorf("%s: code %d, out %q, err %q, asked %v", c.name, code, out, errs, *asked)
		}
	}
}

// Output that cannot be written is said, and is never a 0: the command has
// ended well and knows nothing of it. "made-" starts like the key's value, so
// it is held back and written only at the end.
func TestWithKeysSaysWhenOutputIsLost(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("no /dev/full here")
	}
	defer full.Close()
	url, _ := keyDaemon(t)
	for script, want := range map[string]int{"echo hello": 1, "printf made-": 1, "echo hello; exit 7": 7} {
		var errs strings.Builder
		cmd := withKeysCmd(t, url, "A", "--", "sh", "-c", script)
		cmd.Stdout, cmd.Stderr = full, &errs
		_ = cmd.Run()
		if code := cmd.ProcessState.ExitCode(); code != want || !strings.Contains(errs.String(), "not all of its output") {
			t.Errorf("%s: code %d, want %d; said %q", script, code, want, errs.String())
		}
	}
}

func TestWithKeysList(t *testing.T) {
	url, _ := keyDaemon(t)
	code, out, errs := finish(t, withKeysCmd(t, url, "-list"))
	if code != 0 || out != "A (this repo): For tests\nSHORT (everywhere, asks a person first)\n" || errs != "" {
		t.Fatalf("code %d, out %q, err %q", code, out, errs)
	}
}

func TestWithKeysOutsideASessionAndWithNoDaemon(t *testing.T) {
	cmd := withKeysCmd(t, "", "A", "--", "true")
	if code, _, errs := finish(t, cmd); code != 125 || !strings.Contains(errs, "not a ccmux session") {
		t.Errorf("outside: code %d, %q", code, errs)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	code, _, errs := finish(t, withKeysCmd(t, gone.URL, "-list"))
	if code != 125 || !strings.Contains(errs, "could not be reached") || !strings.Contains(errs, "sandbox for shell commands") {
		t.Errorf("no daemon: code %d, %q", code, errs)
	}
}

func TestWithKeysPassesSignalsOnAndStreams(t *testing.T) {
	url, _ := keyDaemon(t)
	cmd := withKeysCmd(t, url, "A", "--", "sh", "-c", `trap 'echo got it; exit 5' TERM; echo ready; while :; do sleep 0.05; done`)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	lines := bufio.NewScanner(pipe)
	// The command still runs: this line only comes if output streams.
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatalf("first line %q", lines.Text())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if !lines.Scan() || lines.Text() != "got it" {
		t.Fatalf("second line %q", lines.Text())
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 5 {
		t.Fatalf("code %d", code)
	}
}

// A program left in the background keeps the pipe open and must not hold
// with-keys; output that is read slowly is still all there.
func TestWithKeysEndsWithItsCommand(t *testing.T) {
	url, _ := keyDaemon(t)
	start := time.Now()
	code, out, _ := finish(t, withKeysCmd(t, url, "A", "--", "sh", "-c", "sleep 20 & echo done"))
	if code != 0 || out != "done\n" || time.Since(start) > 15*time.Second {
		t.Fatalf("code %d, out %q after %s", code, out, time.Since(start))
	}
}
