package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// What a person does to a running session from its page beyond prompting
// and answering cards: switch its permission mode (Shift+Tab in Claude
// Code), stop one of its background tasks (a dev server, a monitor), and
// run a shell command ("! command", Claude Code's bash mode).
// The runner does both on its live query (claudeserve/agent.mjs).

// ErrRunnerSaidNo is an action the runner refused, in its words (a mode it
// does not offer, no running session).
var ErrRunnerSaidNo = errors.New("refused")

// SetMode switches the session's permission mode until it ends or starts
// again.
func (c *Client) SetMode(ctx context.Context, mode string) error {
	return c.action(ctx, "/mode", map[string]string{"mode": mode})
}

// SetEffort changes the session's effort ("" back to the model's own)
// until it ends or starts again.
func (c *Client) SetEffort(ctx context.Context, level string) error {
	return c.action(ctx, "/effort", map[string]string{"effort": level})
}

// SetModel switches the session's model for subsequent turns until it ends
// or starts again.
func (c *Client) SetModel(ctx context.Context, model string) error {
	return c.action(ctx, "/model", map[string]string{"model": model})
}

// StopTask stops one of the session's background tasks.
func (c *Client) StopTask(ctx context.Context, taskID string) error {
	return c.action(ctx, "/task/"+url.PathEscape(taskID)+"/stop", struct{}{})
}

// ShellResult is a person's "! command" as it ran in the session
// (claudeserve/shellmode.mjs): its output, cut and marked by the runner when
// long, and its exit code.
type ShellResult struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Code   int    `json:"code"`
}

// ShellWithin bounds a shell command's call: the runner stops the command
// at 120 s, and this leaves it the time to say so.
const ShellWithin = 150 * time.Second

// RunShell runs command in the session, as the person, and answers its
// output. Claude gets it with the next prompt. A runner from before this
// route answers 404, said as its "no" so the page reads why.
func (c *Client) RunShell(ctx context.Context, command string) (ShellResult, error) {
	var out ShellResult
	hc := *c.http
	hc.Timeout = ShellWithin
	err := c.post(ctx, &hc, "/shell", map[string]string{"command": command}, &out)
	if errors.Is(err, errNoRoute) {
		return out, fmt.Errorf("%w: this session's runner is from before shell commands; restart the session to use them", ErrRunnerSaidNo)
	}
	return out, err
}

// LoginServer is a saved login a session holds: the runner adds an MCP
// server login-<Name> for it, whose address is the daemon's own door for
// the login ID (api/logins_door.go). The runner builds that address and its
// header from its own pane and token, so neither is sent.
type LoginServer struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// LoginsSet is what the runner made of the logins it was handed: the
// servers it added and removed, and why one did not connect.
type LoginsSet struct {
	Added   []string          `json:"added"`
	Removed []string          `json:"removed"`
	Errors  map[string]string `json:"errors"`
}

// SetLogins hands the runner every login its session holds now. Its
// browser servers are changed in the running session, tools and all, with
// no restart. A runner from before this route answers 404.
func (c *Client) SetLogins(ctx context.Context, list []LoginServer) (LoginsSet, error) {
	var out LoginsSet
	if list == nil {
		list = []LoginServer{}
	}
	err := c.post(ctx, c.http, "/logins", map[string]any{"logins": list}, &out)
	return out, err
}

// action posts one page action; a 409 is the runner's "no" in its words.
func (c *Client) action(ctx context.Context, path string, in any) error {
	return c.post(ctx, c.http, path, in, nil)
}

// errNoRoute is a runner that does not know the route (an older build).
var errNoRoute = errors.New("no such route")

// post posts in to path and reads the answer into out when it is not nil.
func (c *Client) post(ctx context.Context, hc *http.Client, path string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://runner"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		if out == nil {
			return nil
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var said struct{ Error string }
	if res.StatusCode == http.StatusConflict && json.Unmarshal(body, &said) == nil && said.Error != "" {
		return fmt.Errorf("%w: %s", ErrRunnerSaidNo, said.Error)
	}
	if res.StatusCode == http.StatusNotFound {
		return fmt.Errorf("runner POST %s: %w", path, errNoRoute)
	}
	return fmt.Errorf("runner POST %s: HTTP %d: %s", path, res.StatusCode, bytes.TrimSpace(body))
}
