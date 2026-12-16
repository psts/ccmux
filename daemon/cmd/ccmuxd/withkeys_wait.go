package main

import (
	"errors"
	"fmt"
	"io"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

// Some keys ask a person first. The daemon then answers "waiting" with no
// value, and with-keys asks again until there is an answer. Claude Code's
// shell stops a command at two minutes unless it is told otherwise, so this
// gives up before that and says to run the same command again: the ask
// stays, and the second run finds the answer.

// keyWait is how long a run waits for a person, in all and per question.
type keyWait struct {
	total time.Duration // from the first answer that said "waiting"
	hold  time.Duration // how long the daemon may hold one request back
	retry time.Duration // the pause after a question that did not get through
}

var waitForPerson = keyWait{total: 100 * time.Second, hold: 20 * time.Second, retry: time.Second}

// askTimeout is how long a request may take that is not held back.
const askTimeout = 15 * time.Second

// valuesOnceAllowed is the keys' values, after a person allowed them where
// one of the keys wants that.
func (d *keyDoor) valuesOnceAllowed(names, command []string, wait keyWait, stderr io.Writer) ([]store.KeyValue, error) {
	in := keyRequest(names, command)
	got, err := d.values(names, in, askTimeout)
	if err != nil || got.waiting == 0 {
		return got.values, err
	}
	fmt.Fprintf(stderr, "ccmuxd with-keys: waiting up to %d seconds for a person to allow this in ccmux.\n", int(wait.total.Seconds()))
	for end := time.Now().Add(wait.total); ; {
		left := time.Until(end)
		if left <= 0 {
			return nil, stillWaiting(err)
		}
		hold := min(wait.hold, left)
		in["wait"] = hold.Milliseconds() + 1 // never 0, which is "do not wait"
		got, err = d.values(names, in, hold+askTimeout)
		switch {
		case errors.Is(err, errNotNow): // the daemon restarts: the ask is kept
			time.Sleep(min(wait.retry, left))
		case err != nil || got.waiting == 0:
			return got.values, err
		}
	}
}

// stillWaiting is what a run ends with when its time is up. last is why the
// last question got no answer, nil when the daemon did say "waiting".
func stillWaiting(last error) error {
	const again = "Run the same command again once they have allowed it: they are not asked twice"
	if last != nil {
		return fmt.Errorf("a person was asked, but whether they answered is not known, so the command was not run: %w. %s", last, again)
	}
	return errors.New("still waiting for a person, so the command was not run. " + again)
}

// errNotNow is a daemon that could not be reached, or that could not answer
// at this moment.
var errNotNow = errors.New("the ccmux daemon gave no answer")
