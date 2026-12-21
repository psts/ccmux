package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// workAsk bounds BackgroundWork: the task queue asks it while it holds the
// queue's lock.
const workAsk = 3 * time.Second

// BackgroundWork says whether the session has background work running: a
// shell command, a monitor, a helper it sent off. A dev server counts, there
// is no telling it from a command that waits for something.
func (s *Supervisor) BackgroundWork(id string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), workAsk)
	defer cancel()
	snap, err := s.dial(s.paths.Socket(id)).Snapshot(ctx)
	if err != nil {
		return false, err
	}
	var body struct {
		Info struct {
			Tasks []json.RawMessage `json:"tasks"`
		} `json:"info"`
	}
	if err := json.Unmarshal(snap.Body, &body); err != nil {
		return false, fmt.Errorf("runner snapshot: %w", err)
	}
	return len(body.Info.Tasks) > 0, nil
}
