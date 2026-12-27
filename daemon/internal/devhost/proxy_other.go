//go:build !linux

package devhost

import (
	"context"
	"errors"
	"net"
	"os"
)

func dialDevMuxUnix(ctx context.Context, socketPath string) (net.Conn, error) {
	fi, err := os.Lstat(socketPath)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("devmux: refusing to follow symlink at socket path")
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("devmux: path is not a unix socket")
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", socketPath)
}
