package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// The Sandbox tab of Settings: the caps every session and job service runs
// under, whether task and thread work is walled, and what this host
// allows. Routes of their own, not fields of /v1/settings: a save here
// rewrites systemd unit files, and the answer carries a probe of the host.

// sandboxService is the daemon's side of the walls (cmd/ccmuxd/sandbox.go).
type sandboxService interface {
	// Host is what this host allows: asked now when fresh, else the last
	// answer.
	Host(fresh bool) walls.Host
	// Apply makes the units' caps what the settings say.
	Apply(walls.Settings) error
}

// SetSandbox turns the sandbox routes on. Without it (macOS, a host with no
// systemd) they answer that there is nothing to wall here.
func (s *Server) SetSandbox(sb sandboxService) { s.sandbox = sb }

// sandboxView is what the routes answer: the settings as saved, the
// defaults (what "reset" means), and the host.
type sandboxView struct {
	Settings walls.Settings `json:"settings"`
	Defaults walls.Settings `json:"defaults"`
	Host     walls.Host     `json:"host"`
}

// sandboxOff answers for a daemon that runs no units, and reports whether
// it did.
func (s *Server) sandboxOff(w http.ResponseWriter) bool {
	if s.sandbox != nil {
		return false
	}
	writeError(w, http.StatusServiceUnavailable, "this daemon runs no session or job services, so there is nothing to cap or wall")
	return true
}

func (s *Server) writeSandbox(w http.ResponseWriter, fresh bool) {
	set, err := s.mgr.Sandbox()
	if err != nil {
		// Never the defaults on a failed read: a page that showed "off" and
		// saved would switch the walls off.
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sandboxView{Settings: set, Defaults: walls.Defaults(), Host: s.sandbox.Host(fresh)})
}

// getSandbox: GET /v1/sandbox.
func (s *Server) getSandbox(w http.ResponseWriter, _ *http.Request) {
	if s.sandboxOff(w) {
		return
	}
	s.writeSandbox(w, false)
}

// checkSandbox: POST /v1/sandbox/check asks the host again (a person ran
// the fix and wants to see it worked).
func (s *Server) checkSandbox(w http.ResponseWriter, _ *http.Request) {
	if s.sandboxOff(w) {
		return
	}
	s.writeSandbox(w, true)
}

// putSandbox: PUT /v1/sandbox saves the settings whole and applies the
// caps. The walls apply to each unit at its next start; switching them on
// asks the host afresh, so the answer says at once whether it can.
func (s *Server) putSandbox(w http.ResponseWriter, r *http.Request) {
	if s.sandboxOff(w) {
		return
	}
	var set walls.Settings
	if !decodeJSON(w, r, &set) {
		return
	}
	if err := s.mgr.SetSandbox(set); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, walls.ErrBadSettings) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	if err := s.sandbox.Apply(set); err != nil {
		writeError(w, http.StatusInternalServerError, "saved, and the units' caps were not updated: "+err.Error())
		return
	}
	s.notifyAllSandboxChanged()
	s.writeSandbox(w, set.On)
}

const (
	maxViolationBytes     = 64 * 1024
	maxViolationEntries   = 100
	sandboxControlTimeout = 3 * time.Second
	maxControlReplyBytes  = 16 * 1024
)

var errSandboxNoControl = errors.New("session is not running behind srt")

type sandboxViolation struct {
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// sessionSandboxViolations: GET /v1/sessions/{id}/sandbox-violations returns
// the tail of a session's srtwrap violations.jsonl log. Gated by the daemon
// API token (never open to pane tokens).
func (s *Server) sessionSandboxViolations(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	sess, err := s.runnerRows.RunnerSession(r.PathValue("id"))
	if err != nil || sess == nil {
		writeRunnerError(w, orNoRunner(err))
		return
	}
	list, err := readSandboxViolations(s.runners.ViolationsFile(sess.ID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"violations": list})
}

func openNoSymlink(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, errors.New("sandbox violation log must not be a symlink")
		}
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, errors.New("sandbox violation log must be a regular file")
	}
	return f, info, nil
}

func readSandboxViolations(path string) ([]sandboxViolation, error) {
	if path == "" {
		return []sandboxViolation{}, nil
	}
	f, info, err := openNoSymlink(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []sandboxViolation{}, nil
		}
		return nil, err
	}
	defer f.Close()

	dropFirst := false
	if info.Size() > maxViolationBytes {
		if _, err := f.Seek(info.Size()-maxViolationBytes, io.SeekStart); err != nil {
			return nil, err
		}
		dropFirst = true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxViolationBytes))
	if err != nil {
		return nil, err
	}
	return parseViolationLines(data, dropFirst), nil
}

func parseViolationLines(data []byte, dropFirst bool) []sandboxViolation {
	if dropFirst {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			data = data[idx+1:]
		} else {
			return []sandboxViolation{}
		}
	}
	out := []sandboxViolation{}
	for _, raw := range bytes.Split(data, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var ev sandboxViolation
		if json.Unmarshal(line, &ev) != nil || ev.Target == "" {
			continue
		}
		out = append(out, ev)
	}
	if len(out) > maxViolationEntries {
		out = out[len(out)-maxViolationEntries:]
	}
	return out
}

type sandboxAllowRequest struct {
	Host    string `json:"host"`
	Domain  string `json:"domain"`
	Port    *int   `json:"port"`
	Folder  string `json:"folder"`
	Persist bool   `json:"persist"`
}

func countAllowTargets(in sandboxAllowRequest) int {
	n := 0
	if strings.TrimSpace(in.Host) != "" {
		n++
	}
	if strings.TrimSpace(in.Domain) != "" {
		n++
	}
	if in.Port != nil {
		n++
	}
	if strings.TrimSpace(in.Folder) != "" {
		n++
	}
	return n
}

// sessionSandboxAllow: POST /v1/sessions/{id}/sandbox-allow sends a live
// allowHost or allowDomain command over the session's host-side srt-ctl.sock,
// and optionally persists host/domain, local port, or extra writable folder
// to the session's per-repo sandbox policy. Gated by the daemon API token
// (human-only; never open to pane tokens).
func (s *Server) sessionSandboxAllow(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	sess, err := s.runnerRows.RunnerSession(r.PathValue("id"))
	if err != nil || sess == nil {
		writeRunnerError(w, orNoRunner(err))
		return
	}
	var in sandboxAllowRequest
	if !decodeJSON(w, r, &in) {
		return
	}
	if countAllowTargets(in) != 1 {
		writeError(w, http.StatusBadRequest, "provide exactly one of host, domain, port, or folder")
		return
	}
	if strings.TrimSpace(in.Folder) != "" {
		s.allowSandboxFolder(w, sess, in.Folder)
		return
	}
	if in.Port != nil {
		s.allowSandboxPort(w, sess, *in.Port, in.Persist)
		return
	}
	s.allowSandboxHost(w, sess, in.Host, in.Domain, in.Persist)
}

func (s *Server) allowSandboxFolder(w http.ResponseWriter, sess *store.RunnerSession, rawFolder string) {
	folder := strings.TrimSpace(rawFolder)
	if !s.persistRepoSandboxChange(w, sess, func(p *walls.RepoPolicy) {
		p.ExtraWrite = append(p.ExtraWrite, folder)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"allowed":         filepath.Clean(folder),
		"persisted":       true,
		"restartRequired": true,
	})
}

func (s *Server) allowSandboxPort(w http.ResponseWriter, sess *store.RunnerSession, port int, persist bool) {
	if port < 1 || port > 65535 {
		writeError(w, http.StatusBadRequest, "port must be between 1 and 65535")
		return
	}
	if !persist {
		writeError(w, http.StatusBadRequest, "local port allow requires persist: true and a session restart")
		return
	}
	if !s.persistRepoSandboxChange(w, sess, func(p *walls.RepoPolicy) {
		p.AllowedPorts = append(p.AllowedPorts, port)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"allowed":         fmt.Sprintf("127.0.0.1:%d", port),
		"port":            port,
		"persisted":       true,
		"restartRequired": true,
	})
}

func (s *Server) allowSandboxHost(w http.ResponseWriter, sess *store.RunnerSession, host, domain string, persist bool) {
	cmd, target, err := parseSandboxAllowCmd(host, domain)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if reason := refuseMemberAllow(sess, target); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return
	}
	var ws *model.Workspace
	var key string
	if persist {
		var ok bool
		ws, key, ok = s.sessionRepoSandboxTarget(w, sess)
		if !ok || !s.checkRepoAllowsPersist(w, key) {
			return
		}
	}
	allowed, err := sendSandboxControl(s.runners.ControlSocket(sess.ID), cmd)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errSandboxNoControl) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	if persist {
		if !s.saveRepoSandboxMutation(w, ws, key, func(p *walls.RepoPolicy) {
			p.AllowedHosts = append(p.AllowedHosts, target)
		}) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "allowed": allowed, "persisted": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "allowed": allowed})
}

// refuseMemberAllow is why a task builder or a thread helper is not given
// target live, "" when it may be: any other machine, as before. A port of
// this machine never: a member's are the ones bridged for it at its start
// (the repo's allowed ports, its teammates' servers), and a host rule opens
// through the sandbox's proxy what that list leaves out on purpose, the
// shared browser first of all (walls.IsThisHost).
func refuseMemberAllow(sess *store.RunnerSession, target string) string {
	if sess.Role == "" {
		return ""
	}
	if host, _ := walls.SplitHostRule(target); !walls.IsThisHost(host) {
		return ""
	}
	return "task builders and thread helpers are never given a port of this machine by hand: list the port for the repo (Sandbox…), and the shared browser is not given to them at all"
}

func parseSandboxAllowCmd(host, domain string) (map[string]string, string, error) {
	host = strings.TrimSpace(host)
	domain = strings.TrimSpace(domain)
	if host != "" && domain != "" {
		return nil, "", errors.New("provide either host or domain, not both")
	}
	if host != "" {
		target, ok := walls.ValidHostTarget(host)
		if !ok {
			return nil, "", errors.New("invalid host")
		}
		return map[string]string{"action": "allowHost", "host": target}, target, nil
	}
	if domain != "" {
		target, ok := walls.ValidHostTarget(domain)
		if !ok {
			return nil, "", errors.New("invalid domain")
		}
		return map[string]string{"action": "allowDomain", "domain": target}, target, nil
	}
	return nil, "", errors.New("host or domain is required")
}

func dialSandboxControl(sockPath string) (net.Conn, error) {
	if sockPath == "" {
		return nil, errSandboxNoControl
	}
	if _, err := os.Stat(sockPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errSandboxNoControl
		}
		return nil, err
	}
	return net.DialTimeout("unix", sockPath, sandboxControlTimeout)
}

func decodeSandboxControlReply(line []byte) (string, error) {
	var reply struct {
		OK      bool   `json:"ok"`
		Allowed string `json:"allowed"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &reply); err != nil {
		return "", err
	}
	if reply.OK {
		return reply.Allowed, nil
	}
	if reply.Error == "" {
		return "", errors.New("sandbox control rejected request")
	}
	return "", errors.New(reply.Error)
}

func sendSandboxControl(sockPath string, cmd map[string]string) (string, error) {
	conn, err := dialSandboxControl(sockPath)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(sandboxControlTimeout))
	payload, err := json.Marshal(cmd)
	if err != nil {
		return "", err
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxControlReplyBytes)).ReadBytes('\n')
	if err != nil {
		return "", err
	}
	return decodeSandboxControlReply(line)
}
