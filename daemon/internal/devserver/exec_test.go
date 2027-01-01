package devserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// devExecSpec makes this test binary stand in for `ccmuxd dev-exec`: a
// test that needs Exec in a process of its own starts itself with it set.
const devExecSpec = "CCMUX_TEST_DEV_EXEC_SPEC"

func TestMain(m *testing.M) {
	if spec := os.Getenv(devExecSpec); spec != "" {
		os.Exit(Exec(spec))
	}
	os.Exit(m.Run())
}

func writeTestSpec(t *testing.T, spec Spec) string {
	t.Helper()
	dir := t.TempDir()
	spec.Version, spec.Dir, spec.Log = Version, dir, filepath.Join(dir, "log")
	path := filepath.Join(dir, "spec.json")
	data := `{"version":1,"command":` + quote(spec.Command) + `,"dir":` + quote(dir) + `,"log":` + quote(spec.Log) + `,"env":{"DEV_ONLY":"yes"}}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

func TestExecRunsTheCommandAndKeepsItsStatus(t *testing.T) {
	t.Setenv("CCMUX_SECRET_THING", "leak")
	path := writeTestSpec(t, Spec{Command: `echo out; echo err >&2; echo "dev=$DEV_ONLY secret=${CCMUX_SECRET_THING:-none}"; pwd; exit 7`})
	if code := Exec(path); code != 7 {
		t.Errorf("exit status = %d, want 7", code)
	}
	log, err := os.ReadFile(filepath.Join(filepath.Dir(path), "log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"out\n", "err\n", "dev=yes secret=none", filepath.Dir(path), "ended with status 7"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

func TestExecRefusesAnotherFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(path, []byte(`{"version":99,"command":"true"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Exec(path); code != 2 {
		t.Errorf("exit status = %d, want 2", code)
	}
}

func TestLogNeverGrowsPastItsCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	log, err := openLog(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := log.Write([]byte("line " + strings.Repeat("x", 20) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := log.Write([]byte("the last line\n")); err != nil {
		t.Fatal(err)
	}
	log.Close()
	data, _ := os.ReadFile(path)
	if len(data) > 1000 {
		t.Errorf("log is %d bytes, cap 1000", len(data))
	}
	if !strings.HasSuffix(string(data), "the last line\n") || !strings.HasPrefix(string(data), "line ") {
		t.Errorf("log does not keep whole newest lines:\n%q", data)
	}
	lines, err := tail(path, 3)
	if err != nil || len(lines) != 3 || lines[2] != "the last line" {
		t.Errorf("tail = %q, %v", lines, err)
	}
}

func TestParseUnitState(t *testing.T) {
	st := parseUnitState("ActiveState=failed\nResult=exit-code\nExecMainStatus=3\nActiveEnterTimestamp=@1767260000\n")
	if st.Active != "failed" || st.Result != "exit-code" || st.ExitStatus != 3 || st.Since.Unix() != 1767260000 || !st.Dead() {
		t.Errorf("state = %+v", st)
	}
	if st := parseUnitState("ActiveEnterTimestamp=\n"); st.Active != "" || !st.Since.IsZero() {
		t.Errorf("empty answer = %+v", st)
	}
}

// waitFor polls until ok says yes, and fails the test after five seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestExecPassesAStopOnAndEndsClean(t *testing.T) {
	path := writeTestSpec(t, Spec{Command: `echo $$ > pid; echo up; exec sleep 60`})
	dir := filepath.Dir(path)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), devExecSpec+"="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	logged := func() string { b, _ := os.ReadFile(filepath.Join(dir, "log")); return string(b) }
	waitFor(t, "the command to come up", func() bool { return strings.Contains(logged(), "up\n") })
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("dev-exec ended a stop with %v, want exit 0", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("dev-exec did not end after SIGTERM")
	}
	if _, err := os.Stat("/proc/" + strings.TrimSpace(string(pid))); !os.IsNotExist(err) {
		t.Errorf("the command (pid %s) outlived the stop: %v", strings.TrimSpace(string(pid)), err)
	}
	if !strings.HasSuffix(logged(), "ccmux: stopped\n") {
		t.Errorf("log does not end with the stop:\n%s", logged())
	}
}

func TestALogThatCannotBeWrittenDoesNotFailTheCommand(t *testing.T) {
	log, err := openLog(filepath.Join(t.TempDir(), "log"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	log.f.Close() // every write fails from here on
	for i := 0; i < 3; i++ {
		if n, err := log.Write([]byte("hello\n")); n != 6 || err != nil {
			t.Fatalf("write %d = %d, %v: a failed log write must not reach the command's pipe", i, n, err)
		}
	}
	if !log.failed {
		t.Error("the failure was not noted")
	}
}

func TestTheFirstRunsHeaderOpensTheLog(t *testing.T) {
	path := writeTestSpec(t, Spec{Command: "echo one"})
	for i := 0; i < 2; i++ {
		if code := Exec(path); code != 0 {
			t.Fatalf("run %d ended with %d", i, code)
		}
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "log"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if !strings.HasPrefix(log, "--- ") {
		t.Errorf("the log opens with an empty line:\n%q", log)
	}
	if strings.Count(log, "\n\n--- ") != 1 || strings.Count(log, "one\n") != 2 {
		t.Errorf("two runs are not set off by one empty line:\n%q", log)
	}
}
