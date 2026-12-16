package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

// `ccmuxd with-keys A B -- cmd args` runs a command with the keys A and B
// in its environment, and `ccmuxd with-keys -list` says which keys there
// are. It is a session's way to its keys, so it works with what the
// session's shell has and nothing else: the daemon's address and the
// session's own pane token. It never reads the API token or the database,
// which the sandbox walls hide.

const withKeysHelp = `Run a command with some of this session's keys in its environment.

  ccmuxd with-keys NAME [NAME...] -- command [args...]
  ccmuxd with-keys -list

A key is an environment variable of the command, so $NAME must be expanded
inside the command and not by the shell you type in. Put it in single quotes:

  ccmuxd with-keys A -- sh -c 'curl -H "Authorization: Bearer $A" URL'

In what the command prints, a key's value of 8 characters or more is replaced
by [NAME]. The command's exit code is kept. A program it leaves running in the
background can print no more once the command has ended and it has been quiet
for a few seconds: send its output to a file.

A key marked "asks a person first" is given only after a person allowed this
very command in ccmux. with-keys waits 100 seconds for that. After that it
says so and ends: run the same command again once it is allowed. One yes is
for one run.

Keys are managed by a person, on the thread page: "Keys..." in the menu of a
repo or a group, and Settings > Keys.
`

// The exit codes of with-keys itself, as env(1) and the shells have them.
const (
	exitUsage      = 2
	exitKeysFailed = 125 // no keys, so the command was not run
	exitCannotRun  = 126
	exitNotFound   = 127
)

// cmdWithKeys always ends the process itself: the exit code is the
// command's, and a message of its own is one plain line.
func cmdWithKeys(args []string) error {
	os.Exit(withKeys(args, os.Getenv, os.Stdout, os.Stderr))
	return nil
}

// withKeys is the command, up to its exit code.
func withKeys(args []string, env func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, withKeysHelp)
		return exitUsage
	}
	code, err := 0, error(nil)
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stderr, withKeysHelp)
	case "-list", "--list":
		code, err = listKeys(args[1:], env, stdout)
	default:
		code, err = runWithKeys(args, env, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "ccmuxd with-keys:", err)
	}
	return code
}

// listKeys is -list.
func listKeys(more []string, env func(string) string, stdout io.Writer) (int, error) {
	if len(more) > 0 {
		return exitUsage, errors.New("-list takes nothing after it")
	}
	door, err := keyDoorOf(env)
	if err == nil {
		err = door.list(stdout)
	}
	if err != nil {
		return exitKeysFailed, err
	}
	return 0, nil
}

// runWithKeys is "A B -- cmd args". With an error the command was not run.
func runWithKeys(args []string, env func(string) string, stdout, stderr io.Writer) (int, error) {
	names, command, err := splitWithKeys(args)
	if err != nil {
		return exitUsage, err
	}
	door, err := keyDoorOf(env)
	if err != nil {
		return exitKeysFailed, err
	}
	// Looked up first: a use that could not happen is not logged.
	path, err := exec.LookPath(command[0])
	if err != nil {
		return startCode(err), err
	}
	values, err := door.valuesOnceAllowed(names, command, waitForPerson, stderr)
	if err != nil {
		return exitKeysFailed, err
	}
	return runMasked(path, command, values, stdout, stderr)
}

// splitWithKeys reads "A B -- cmd args".
func splitWithKeys(args []string) (names, command []string, err error) {
	at := slices.Index(args, "--")
	if at < 0 {
		return nil, nil, errors.New("put -- between the keys and the command: ccmuxd with-keys NAME -- command (ccmuxd with-keys -h says more)")
	}
	names, command = args[:at], args[at+1:]
	switch {
	case len(names) == 0:
		return nil, nil, errors.New("name at least one key before -- (ccmuxd with-keys -list shows them)")
	case len(command) == 0 || command[0] == "":
		return nil, nil, errors.New("there is no command after --")
	}
	for _, n := range names {
		if strings.HasPrefix(n, "-") {
			return nil, nil, fmt.Errorf("%q is not an option here (ccmuxd with-keys -h says more)", n)
		}
	}
	return names, command, nil
}

// startCode is the exit code for a command that cannot be started.
func startCode(err error) int {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return exitNotFound
	}
	return exitCannotRun
}

// keyDoor is the pane's own keys route on the daemon.
type keyDoor struct {
	url, token string
	client     *http.Client
}

func keyDoorOf(env func(string) string) (*keyDoor, error) {
	base, pane, token := env("CCMUX_DAEMON_URL"), env("CCMUX_PANE_ID"), env("CCMUX_PANE_TOKEN")
	if base == "" || pane == "" || token == "" {
		return nil, errors.New("this is not a ccmux session, so it has no keys (CCMUX_DAEMON_URL, CCMUX_PANE_ID and CCMUX_PANE_TOKEN are not all set)")
	}
	return &keyDoor{
		url:   strings.TrimRight(base, "/") + "/v1/panes/" + url.PathEscape(pane) + "/keys",
		token: token,
		// Straight to the daemon: a proxy in the environment must not see a
		// key, and nor must an address the answer points at.
		client: &http.Client{
			Transport:     &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// maxSentCommand is far more of a command than the log keeps, and little
// enough for the daemon to take.
const maxSentCommand = 256 << 10

// keyRequest asks for the keys' values for a command. The command goes as
// its arguments, in bytes: an approval is for exactly these. One that is too
// long goes as its start, which is enough for the use log and not for a key
// that asks a person first.
func keyRequest(names, command []string) map[string]any {
	in := map[string]any{"names": names}
	if text := strings.Join(command, " "); len(text) > maxSentCommand {
		in["command"] = text[:maxSentCommand]
		return in
	}
	argv := make([][]byte, 0, len(command))
	for _, a := range command {
		argv = append(argv, []byte(a))
	}
	in["argv"] = argv
	return in
}

// keyAnswer is the keys' values, or the number of the ask that waits for a
// person.
type keyAnswer struct {
	values  []store.KeyValue
	waiting int64
}

// values asks for the keys' values; the daemon records the use.
func (d *keyDoor) values(names []string, in map[string]any, timeout time.Duration) (keyAnswer, error) {
	var out struct {
		Values  map[string]string
		Waiting int64
	}
	if err := d.ask(in, &out, timeout); err != nil || out.Waiting != 0 {
		return keyAnswer{waiting: out.Waiting}, err
	}
	var got keyAnswer
	for _, n := range names {
		v, ok := out.Values[n]
		if !ok {
			return keyAnswer{}, fmt.Errorf("the daemon did not answer with %s", n)
		}
		got.values = append(got.values, store.KeyValue{Name: n, Value: store.Secret(v)})
	}
	return got, nil
}

// list prints the names, where each is kept, and the notes.
func (d *keyDoor) list(w io.Writer) error {
	var out struct {
		Keys []struct {
			Name, Note, Level string
			Ask               bool
		}
	}
	if err := d.ask(map[string]any{}, &out, askTimeout); err != nil {
		return err
	}
	if len(out.Keys) == 0 {
		_, err := fmt.Fprintln(w, "This session has no keys. A person adds them on the thread page.")
		return err
	}
	level := map[string]string{store.KeyRepo: "this repo", store.KeyWindow: "its window", store.KeyGlobal: "everywhere"}
	for _, k := range out.Keys {
		line := k.Name + " (" + level[k.Level]
		if k.Ask {
			line += ", asks a person first"
		}
		line += ")"
		if k.Note != "" {
			line += ": " + k.Note
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// ask sends one request. An error that may be gone in a moment, as while the
// daemon restarts, is an errNotNow.
func (d *keyDoor) ask(in, out any, timeout time.Duration) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("the daemon's address is not one: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: it could not be reached: %w. If Claude Code's own sandbox for shell commands is on, that is the likely cause: a command in it reaches no address on this machine", errNotNow, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return refusal(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%w that could be read", errNotNow)
	}
	return nil
}

// refusal is the daemon's own words for why not.
func refusal(resp *http.Response) error {
	var said struct{ Error string }
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(raw, &said) != nil || said.Error == "" {
		said.Error = "the daemon answered " + resp.Status
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("%w: %s", errNotNow, said.Error)
	}
	return errors.New(said.Error)
}

// keyEnv is the environment of the command: this one's, and the keys.
func keyEnv(values []store.KeyValue) []string {
	env := os.Environ()
	for _, v := range values {
		env = append(env, v.Name+"="+string(v.Value))
	}
	return env
}
