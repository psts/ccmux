package runner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"syscall"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
	"github.com/google/uuid"
)

// A clean start (store/cleanstart.go): the person's message opens a new
// conversation instead of continuing one whose prompt cache has gone cold.
// It rides on the message itself (Prompt.Clean), so the move and the
// message happen under one hold of the session's lock: nothing can land
// in the old conversation between them.

// ErrCleanRefused is a clean start that cannot be made now, in its words.
var ErrCleanRefused = errors.New("no clean start")

// cleanAsk bounds asking a runner whether it is between turns.
const cleanAsk = 5 * time.Second

// cleanStart gives sess a new conversation when key asks for one, and
// starts its runner again on it. Called with the session's lock held. A
// key whose clean start was made already is a message sent again: it goes
// into the conversation that start made. An agent is refused (its base
// says when it starts fresh), and so is a session in the middle of a turn,
// which a restart would cut off.
func (s *Supervisor) cleanStart(sess *store.RunnerSession, key string) error {
	if key == "" || sess.LeftFor(key) {
		return nil
	}
	if sess.Kind == store.SessionAgent {
		return fmt.Errorf("%w: an agent starts fresh by its own base's rule", ErrCleanRefused)
	}
	running := sess.Wanted != store.SessionAsleep
	if running {
		if err := s.betweenTurns(sess.ID); err != nil {
			return err
		}
	}
	conv, now := uuid.NewString(), s.millis()
	left := store.LeftConversation{ID: sess.ConversationID(), At: now, Key: key, SDK: s.runningSDK(*sess)}
	if err := s.st.StartCleanConversation(sess.ID, left, conv, now); err != nil {
		return err
	}
	s.removeStaleAgyLoadout(sess.ID, left.ID, conv)
	sess.Conversation, sess.FreshNext, sess.Left = conv, false, append(sess.Left, left)
	log.Printf("runner: session %s: a clean start, from %s to %s", short(sess.ID), short(left.ID), short(conv))
	if s.CleanStarted != nil {
		// Off this session's lock: what it hears takes other locks (a side
		// thread's), and a person's stand-down holds that thread's lock while
		// it sends this session a notice, which waits for this one.
		go s.CleanStarted(*sess)
	}
	s.announce(sess.ID)
	if running {
		s.restartClean(*sess)
	}
	return nil // asleep: the message wakes it, and its start reads the new conversation
}

// StartOver gives a session a new conversation with no message: its
// person's "Start over" (and /clear typed on the thread page). The old
// conversation is kept above a divider, as a clean start's is, and a restart
// later comes back on the new one, which Claude Code's own /clear does not
// (it switches conversation inside the runner, and the daemon resumes the
// old one at the next start). Refused like a clean start: an agent, or a
// session in the middle of a turn.
func (s *Supervisor) StartOver(sessionID string) error {
	defer s.lock(sessionID)()
	sess, err := s.row(sessionID)
	if err != nil {
		return err
	}
	if sess.Wanted == store.SessionDone {
		return ErrSessionDone
	}
	return s.cleanStart(sess, "over-"+uuid.NewString())
}

// betweenTurns refuses a clean start while a session's runner may be in
// the middle of a turn, which a restart would cut off. A runner with no
// socket, or none listening on it, is starting or down and has no turn to
// cut. One that does not answer in time (slow under load) may be mid-turn,
// so it is refused too.
func (s *Supervisor) betweenTurns(sessionID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanAsk)
	defer cancel()
	h, err := s.dial(s.paths.Socket(sessionID)).Hello(ctx)
	switch {
	case err == nil && h.Busy:
		return fmt.Errorf("%w: Claude is working right now; send it again when the turn has ended", ErrCleanRefused)
	case err == nil, runnerDown(err):
		if err != nil {
			log.Printf("runner: session %s: clean start finds its runner down: %v", short(sessionID), err)
		}
		return nil
	default:
		log.Printf("runner: session %s: clean start refused, its runner did not answer: %v", short(sessionID), err)
		return fmt.Errorf("%w: Claude did not answer in time; send it again in a moment", ErrCleanRefused)
	}
}

// runnerDown says a call failed because no runner listens on the socket.
func runnerDown(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// restartClean starts the runner again on the row's new conversation. One
// that did not restart is marked for a restart between turns, which tend
// does before it delivers the inbox: the message waits for the new
// conversation rather than going into the old one.
func (s *Supervisor) restartClean(sess store.RunnerSession) {
	if err := s.restartPrepared(sess); err != nil {
		log.Printf("runner: session %s: clean start did not restart it (%v); restarting it at the next pass", short(sess.ID), err)
		s.due.Store(sess.ID, struct{}{})
		s.Kick()
	}
}
