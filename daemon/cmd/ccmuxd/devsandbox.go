package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// A repo's dev server behind the repo's walls.
//
// The command a dev server runs comes from files a session can edit
// (package.json's scripts). So where the repo's own sessions run behind
// walls, the server runs behind the same ones: its sandbox is built by the
// functions that build a session's, for a session of the repo that is
// nobody's (no role, no kind), with the repo's own mode. It is never wider
// than a session's, and narrower where a server has no use for what a
// session has: no GitHub push, no ssh, no Claude login, no chrome-pool.
//
// Its files live with the pane sandboxes' (panesandbox.go), which every
// walled unit is already kept out of. Its own loopback is reached through
// its dev-mux socket, as a walled session's is.

// devSandboxID names a repo's dev server among the sandboxes' files. It is
// short: the socket's path has to fit a Unix socket's 107 characters.
func devSandboxID(wsID string) string {
	sum := sha256.Sum256([]byte(wsID))
	return "dev-" + hex.EncodeToString(sum[:6])
}

// devSandboxPaths is where a walled dev server's sandbox keeps its files.
type devSandboxPaths struct {
	pane paneSandboxPaths
	// sockDir is writable inside the sandbox and holds devMux, the socket
	// the host reaches the sandbox's own loopback through.
	sockDir, devMux string
}

func (s *sandbox) devPaths(wsID string) devSandboxPaths {
	id := devSandboxID(wsID)
	sockDir := filepath.Join(s.paneRunDir(), id+".d")
	return devSandboxPaths{pane: s.panePaths(id), sockDir: sockDir, devMux: filepath.Join(sockDir, "dev-mux.sock")}
}

// devSession is the session a repo's dev server is walled as: one of the
// repo's own, in its main folder.
func devSession(repo devserver.Repo) store.RunnerSession {
	return store.RunnerSession{ID: devSandboxID(repo.ID), WorkspaceID: repo.ID, Repo: repo.Dir, Cwd: repo.Dir}
}

// devPolicy is the sandbox a repo's dev server runs in now, and whether it
// is walled at all. Settings or a policy that cannot be read are an error:
// "open" is never guessed.
func (s *sandbox) devPolicy(repo devserver.Repo) (resolvedSessionSandbox, bool, error) {
	res, err := s.resolveSessionPolicy(devSession(repo))
	if err != nil {
		return res, false, err
	}
	res.policy.SSHOptIn = walls.SSHOptInOff // a server gets no ssh, whatever its repo's sessions get
	return res, panePolicyWalled(res), nil
}

// devMode is devserver.Host.Mode: the repo's sandbox mode for its dev
// server ("" is open) and a mark of what its walls are built from. It
// writes nothing.
func (s *sandbox) devMode(repo devserver.Repo) (string, string, error) {
	res, walled, err := s.devPolicy(repo)
	if err != nil || !walled {
		return "", "", err
	}
	sig, err := s.sandboxSignature(devSession(repo), res)
	if err != nil {
		return "", "", err
	}
	return string(res.mode), sig, nil
}

// devWalls is devserver.Host.Walls: the walls of the repo's next start.
// For a walled repo it writes the sandbox's spec and answers with the
// launcher that reads it.
func (s *sandbox) devWalls(repo devserver.Repo) (devserver.Walls, error) {
	mode, sig, err := s.devMode(repo)
	if err != nil || mode == "" {
		return devserver.Walls{}, err
	}
	if s.srtWrap == nil {
		return devserver.Walls{}, errors.New("its repo's sandbox is on, and this daemon has no sandbox launcher")
	}
	spec, env, dp, err := s.devSrtSpec(repo)
	if err != nil {
		return devserver.Walls{}, fmt.Errorf("its repo's sandbox is on (%s) and its walls could not be built: %w", mode, err)
	}
	script, node, err := s.srtWrap()
	if err != nil {
		return devserver.Walls{}, fmt.Errorf("its repo's sandbox is on (%s) and the sandbox launcher is not ready: %w", mode, err)
	}
	if err := writePaneSandboxFile(dp.pane.specFile, spec); err != nil {
		return devserver.Walls{}, fmt.Errorf("its sandbox spec could not be written: %w", err)
	}
	return devserver.Walls{Mode: mode, Sig: sig, Argv: []string{node, script, "--spec", dp.pane.specFile, "--"}, Env: env}, nil
}

// devSrtSpec builds the sandbox of a walled repo's dev server.
func (s *sandbox) devSrtSpec(repo devserver.Repo) (*walls.SrtSpec, map[string]string, devSandboxPaths, error) {
	dp := s.devPaths(repo.ID)
	res, _, err := s.devPolicy(repo)
	if err != nil {
		return nil, nil, dp, err
	}
	if err := s.host.SrtReady(); err != nil {
		return nil, nil, dp, err
	}
	if err := s.ensurePaneDirs(dp.pane); err != nil {
		return nil, nil, dp, err
	}
	if err := os.MkdirAll(dp.sockDir, 0o700); err != nil {
		return nil, nil, dp, fmt.Errorf("dev server socket folder: %w", err)
	}
	allowWrite, denyWrite, env, checkWriteDir, err := s.paneSrtPaths("", dp.pane.ownDir, res)
	if err != nil {
		return nil, nil, dp, err
	}
	spec, err := s.buildPaneSrtSpec(devSession(repo), dp.pane, res, allowWrite, denyWrite, checkWriteDir)
	if err != nil {
		return nil, nil, dp, err
	}
	if err := s.narrowDevSpec(spec, dp, repo.ID); err != nil {
		return nil, nil, dp, err
	}
	if err := spec.Validate(); err != nil {
		return nil, nil, dp, fmt.Errorf("invalid dev server sandbox spec: %w", err)
	}
	return spec, env, dp, nil
}

// narrowDevSpec turns a session's sandbox into a dev server's: the socket
// the host reaches its loopback through, no GitHub push, no way to
// chrome-pool, and none of the repo's own ports carried out to the host. A bridged port is taken inside
// the sandbox by the bridge, so the server could not bind it; and what it
// would reach on the host is the relay back into this same sandbox.
func (s *sandbox) narrowDevSpec(spec *walls.SrtSpec, dp devSandboxPaths, wsID string) error {
	spec.GitHubPush = false
	drop := map[int]bool{}
	if ports, ok := s.mgr.DevPorts(wsID); ok {
		for _, h := range ports.Hostnames {
			drop[h.Port] = true
		}
	}
	// chrome-pool's port, which a Standard session is bridged to: whoever
	// reaches it can run code on the host, outside every wall, and a dev
	// server drives no browser.
	if p, ok := walls.LoopbackPort(s.chromePoolURL); ok {
		drop[p] = true
	}
	spec.AllowedLoopbackPorts = slices.DeleteFunc(spec.AllowedLoopbackPorts, func(p int) bool { return drop[p] })
	spec.LoopbackPortMaps = slices.DeleteFunc(spec.LoopbackPortMaps, func(m walls.LoopbackPortMap) bool { return drop[m.LocalPort] || drop[m.HostPort] })
	if err := spec.OpenDaemonDirs(dp.sockDir); err != nil {
		return err
	}
	spec.AllowRead = append(spec.AllowRead, dp.sockDir)
	spec.DevMuxSocket = dp.devMux
	spec.AllowUnixSockets = append(spec.AllowUnixSockets, dp.devMux)
	spec.Normalize()
	return nil
}

// cleanupDevSandbox removes what a repo's walled dev server left: its
// sandbox's spec, sockets and own folder.
func (s *sandbox) cleanupDevSandbox(wsID string) {
	dp := s.devPaths(wsID)
	s.cleanupPaneSandbox(devSandboxID(wsID), true)
	_ = os.RemoveAll(dp.sockDir)
}
