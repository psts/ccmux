package devserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
