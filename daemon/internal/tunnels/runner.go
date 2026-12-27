package tunnels

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

// Process represents a running host-side SSH child process.
type Process interface {
	Wait() error
	Stop() error
}

// Runner launches an SSH process with the given arguments (excluding argv[0]).
type Runner interface {
	Start(ctx context.Context, args []string) (Process, error)
}

// SSHArgs builds the exact ssh command-line arguments for a local port-forward
// tunnel. The leading "--" plus store.Tunnel validation prevents SSH option
// injection via SSHTarget.
func SSHArgs(t store.Tunnel) []string {
	forward := fmt.Sprintf("127.0.0.1:%d:%s", t.LocalPort, net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)))
	return []string{
		"-N",
		"-L", forward,
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=10",
		"--",
		t.SSHTarget,
	}
}

type execRunner struct {
	bin string
}

func defaultRunner() Runner {
	return &execRunner{bin: "ssh"}
}

func (r *execRunner) Start(_ context.Context, args []string) (Process, error) {
	bin := r.bin
	if bin == "" {
		bin = "ssh"
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	buf := &cappedBuffer{max: 4096}
	cmd.Stderr = buf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stderr: buf, done: make(chan struct{})}, nil
}

type execProcess struct {
	cmd    *exec.Cmd
	stderr *cappedBuffer
	once   sync.Once
	done   chan struct{}
	err    error
}

func (p *execProcess) Wait() error {
	p.once.Do(func() {
		err := p.cmd.Wait()
		if err != nil {
			if msg := p.stderr.lastLine(); msg != "" {
				err = fmt.Errorf("%w: %s", err, msg)
			}
		}
		p.err = err
		close(p.done)
	})
	<-p.done
	return p.err
}

func (p *execProcess) Stop() error {
	if p.cmd.Process == nil {
		return nil
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.done:
		return nil
	case <-time.After(2 * time.Second):
	}
	err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.max {
		take := p
		if rem := b.max - b.buf.Len(); len(take) > rem {
			take = take[:rem]
		}
		_, _ = b.buf.Write(take)
	}
	return len(p), nil
}

func (b *cappedBuffer) lastLine() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(b.buf.String()), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			return s
		}
	}
	return ""
}

func defaultTCPProbe(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}
