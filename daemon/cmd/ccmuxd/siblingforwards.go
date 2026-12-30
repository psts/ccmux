package main

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"

	"ccmux.dev/ccmuxd/internal/devhost"
)

// The sibling forwarder's host ports, kept in the daemon's settings so that
// they outlive it (devhost.Forwarder.Restore). A running sandbox's bridge to
// another repo's dev server names the host port it was started with; a
// person can press Restart on a co-worker after a deploy, nobody does on a
// task builder.

// siblingForwardsKey is the setting the choices are kept under.
const siblingForwardsKey = "sandbox_sibling_forwards"

// savedForward is one choice as it is stored.
type savedForward struct {
	WorkspaceID string `json:"ws"`
	Port        int    `json:"port"`
	HostPort    int    `json:"hostPort"`
}

// forwardSettings is the slice of the registry the choices are kept in.
type forwardSettings interface {
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
}

// loadSiblingForwards reads the saved choices; none is an empty map.
func loadSiblingForwards(st forwardSettings) (map[devhost.ForwardKey]int, error) {
	raw, err := st.GetSetting(siblingForwardsKey)
	if err != nil {
		return nil, err
	}
	out := map[devhost.ForwardKey]int{}
	if raw == "" {
		return out, nil
	}
	var list []savedForward
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("setting %s: %w", siblingForwardsKey, err)
	}
	for _, f := range list {
		out[devhost.ForwardKey{WorkspaceID: f.WorkspaceID, Port: f.Port}] = f.HostPort
	}
	return out, nil
}

// saveSiblingForwards writes the choices, in a fixed order.
func saveSiblingForwards(st forwardSettings) func(map[devhost.ForwardKey]int) error {
	return func(chosen map[devhost.ForwardKey]int) error {
		list := make([]savedForward, 0, len(chosen))
		for k, hostPort := range chosen {
			list = append(list, savedForward{WorkspaceID: k.WorkspaceID, Port: k.Port, HostPort: hostPort})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].WorkspaceID != list[j].WorkspaceID {
				return list[i].WorkspaceID < list[j].WorkspaceID
			}
			return list[i].Port < list[j].Port
		})
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		return st.SetSetting(siblingForwardsKey, string(raw))
	}
}

// restoreSiblingForwards opens the saved host ports again at daemon start,
// before any session's spec is built. Choices that cannot be read are
// logged and the forwarder starts with none: it then chooses new ports, and
// the sandboxes that ran across the restart read stale until restarted,
// which is what every restart did before the choices were kept.
func restoreSiblingForwards(f *devhost.Forwarder, st forwardSettings) {
	saved, err := loadSiblingForwards(st)
	if err != nil {
		log.Printf("sandbox: the sibling forwarder's saved host ports were not read, new ones are chosen: %v", err)
	}
	f.Restore(saved, saveSiblingForwards(st))
}
