package main

import (
	"errors"
	"fmt"
	"os"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// Who holds a repo's ports (devserver.Host.Ports).
//
// An open process's ports are in the listener scan, filed under the repo
// by the pane id it inherited: a session's pane, or the dev server unit's
// own (model.DevServerPane). A walled one listens in its sandbox's own
// network, which the scan never sees: it is asked through its dev-mux
// socket, port by port.

// Own is devserver.Host.Own: the unit's ports, asked of the unit alone.
func (h *devHost) Own(id string, walled bool) []int {
	dp, ok := h.mgr.DevPorts(id)
	if !ok {
		return nil
	}
	return h.ownPorts(id, dp, walled)
}

// Held is devserver.Host.Held.
func (h *devHost) Held(id string) (*devserver.Holder, error) {
	dp, ok := h.mgr.DevPorts(id)
	if !ok {
		return nil, errors.New("unknown repo")
	}
	return h.heldPort(id, dp)
}

// ownPorts is what the repo's dev server unit listens on: every port of
// an open one, and of a walled one the mapped ports that answer inside.
func (h *devHost) ownPorts(id string, dp manager.DevPorts, walled bool) []int {
	var out []int
	if !walled {
		for _, l := range dp.Listeners {
			if l.PaneID == model.DevServerPane(id) {
				out = append(out, l.Port)
			}
		}
		return out
	}
	socket := h.devMuxOf(id)
	for _, hn := range dp.Hostnames {
		if devhost.ProbeTarget(devhost.Target{UnixSocket: socket, TargetPort: hn.Port}) {
			out = append(out, hn.Port)
		}
	}
	return out
}

// heldPort is a mapped port of the repo that somebody else serves: another
// repo (open, or walled and answering through the relay), an open session
// of this one, or a walled session of this one.
func (h *devHost) heldPort(id string, dp manager.DevPorts) (*devserver.Holder, error) {
	mapped := map[int]bool{}
	for _, hn := range dp.Hostnames {
		if hn.HeldBy != "" {
			return &devserver.Holder{By: "repo", Name: hn.HeldBy, Port: hn.Port}, nil
		}
		// Another repo's walled server: the scan sees neither it nor the
		// relay that answers for it on this host.
		if owner := h.relayOwner(hn.Port); owner != "" && owner != id {
			return &devserver.Holder{By: "repo", Name: h.repoName(owner), Port: hn.Port}, nil
		}
		mapped[hn.Port] = true
		if hn.LivePort != 0 {
			mapped[hn.LivePort] = true
		}
	}
	for _, l := range dp.Listeners {
		if mapped[l.Port] && l.PaneID != model.DevServerPane(id) {
			return &devserver.Holder{By: devserver.Session, Name: h.paneName(l.PaneID), Port: l.Port}, nil
		}
	}
	return h.heldInWalledSession(id, dp)
}

// repoName is a repo's name, its id when it is gone.
func (h *devHost) repoName(id string) string {
	if ws := h.mgr.Workspace(id); ws != nil {
		return ws.Name
	}
	return id
}

// paneName is what to call the session behind a pane.
func (h *devHost) paneName(paneID string) string {
	if info, ok := h.mgr.RunnerPane(paneID); ok && info.Name != "" {
		return info.Name
	}
	return "a terminal of this repo"
}

// heldInWalledSession asks each walled session of the repo whether one of
// the mapped ports answers inside it. A port the session's sandbox carries
// out to the host is skipped: what answers there is not the session's own.
// What cannot be read is an error, never "nobody".
func (h *devHost) heldInWalledSession(id string, dp manager.DevPorts) (*devserver.Holder, error) {
	rows, err := h.st.RunnerSessions()
	if err != nil {
		return nil, fmt.Errorf("the repo's sessions: %w", err)
	}
	for _, sess := range rows {
		if !repoOwnSession(sess, id) {
			continue
		}
		socket, walled, err := h.sessionMux(sess.ID)
		if err != nil {
			return nil, fmt.Errorf("whether session %s runs walled: %w", sess.ID, err)
		}
		if !walled {
			continue
		}
		port, err := h.answersIn(sess, socket, dp)
		if err != nil {
			return nil, fmt.Errorf("session %s's sandbox spec: %w", sess.ID, err)
		}
		if port != 0 {
			return &devserver.Holder{By: devserver.Session, Name: sessionName(sess), Port: port}, nil
		}
	}
	return nil, nil
}

// answersIn is the first mapped port a walled session serves itself, 0 for
// none. A spec that is gone is a session on its way down, which serves
// nothing; one that is there and cannot be read is an error: which ports
// it carries out to the host is then unknown, and so is who answers.
func (h *devHost) answersIn(sess store.RunnerSession, socket string, dp manager.DevPorts) (int, error) {
	bridged, err := bridgedPorts(h.paths.SandboxFile(sess.ID))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	for _, hn := range dp.Hostnames {
		if !bridged[hn.Port] && devhost.ProbeTarget(devhost.Target{UnixSocket: socket, TargetPort: hn.Port}) {
			return hn.Port, nil
		}
	}
	return 0, nil
}

func sessionName(sess store.RunnerSession) string {
	for _, name := range []string{sess.Title, sess.Name} {
		if name != "" {
			return name
		}
	}
	return "a session of this repo"
}
