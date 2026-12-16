package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/store"
)

// lingerWait is how long output is still waited for, after the command
// ended, when nothing comes: a program it left in the background holds the
// pipe open for as long as it runs.
const lingerWait = 3 * time.Second

// forwarded are the signals passed on to the command.
var forwarded = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2}

// runMasked runs the command as a child with the keys in its environment
// and their values replaced in its output. stdin is passed as it is. The
// code is the command's own; with an error it was never run.
func runMasked(path string, argv []string, values []store.KeyValue, stdout, stderr io.Writer) (int, error) {
	cmd := exec.Command(path)
	cmd.Args, cmd.Env, cmd.Stdin = argv, keyEnv(values), os.Stdin
	var streams []*maskedStream
	defer func() {
		for _, s := range streams {
			s.close()
		}
	}()
	for _, to := range []io.Writer{stdout, stderr} {
		s, err := newMaskedStream(keys.NewMasker(to, values))
		if err != nil {
			return exitKeysFailed, err
		}
		streams = append(streams, s)
	}
	cmd.Stdout, cmd.Stderr = streams[0].write, streams[1].write

	// Before the start: a signal that comes in between waits here.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, forwarded...)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return startCode(err), err
	}
	var copying sync.WaitGroup
	for _, s := range streams {
		s.write.Close() // the command has its own
		copying.Go(s.copy)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	err := passSignals(cmd.Process, sigs, ended)
	for _, s := range streams {
		s.commandEnded()
	}
	copying.Wait()
	return lostOutput(streams, exitCode(cmd, err), stderr), nil
}

// lostOutput says so when output did not reach its end (a full disk, say),
// and then never answers 0: the command wrote into our pipe and cannot know.
func lostOutput(streams []*maskedStream, code int, stderr io.Writer) int {
	for _, s := range streams {
		if s.failed == nil {
			continue
		}
		fmt.Fprintln(stderr, "ccmuxd with-keys: the command ran, but not all of its output could be written:", s.failed)
		if code == 0 {
			code = 1 // not exitKeysFailed, which says it was not run
		}
	}
	return code
}

// passSignals hands every signal to the command until it has ended.
func passSignals(p *os.Process, sigs <-chan os.Signal, ended <-chan error) error {
	for {
		select {
		case sig := <-sigs:
			_ = p.Signal(sig) // it may have ended just now
		case err := <-ended:
			return err
		}
	}
}

// exitCode is the command's, and 128 and the signal for one that a signal
// ended, as a shell says it.
func exitCode(cmd *exec.Cmd, err error) int {
	if err == nil {
		return 0
	}
	if st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		return 128 + int(st.Signal())
	}
	if code := cmd.ProcessState.ExitCode(); code > 0 {
		return code
	}
	return exitKeysFailed
}

// maskedStream copies one of the command's output streams to a Masker.
type maskedStream struct {
	read, write *os.File
	to          *keys.Masker
	mu          sync.Mutex
	ended       bool
	failed      error // the first write that did not go out; read when copy is done
}

func newMaskedStream(to *keys.Masker) (*maskedStream, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &maskedStream{read: r, write: w, to: to}, nil
}

func (s *maskedStream) close() {
	s.read.Close()
	s.write.Close()
}

// copy runs until the stream ends, or is quiet for lingerWait after the
// command ended: all that was written is copied, however slowly it is read
// at the other end.
func (s *maskedStream) copy() {
	defer func() {
		if err := s.to.Flush(); err != nil && s.failed == nil {
			s.failed = err
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		s.waitOn()
		n, err := s.read.Read(buf)
		if n > 0 {
			if _, werr := s.to.Write(buf[:n]); werr != nil {
				s.failed = werr
				s.read.Close() // nobody reads it: the command is told by its next write
				return
			}
		}
		if err != nil && !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}

// waitOn gives the next read its time limit, once the command has ended.
func (s *maskedStream) waitOn() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		_ = s.read.SetReadDeadline(time.Now().Add(lingerWait))
	}
}

func (s *maskedStream) commandEnded() {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.waitOn()
}
