//go:build linux

package devhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// dialDevMuxUnix opens socketPath without following symlinks in the parent
// directory or final component, verifies the target is a Unix domain socket
// owned by the current user, and dials the pinned inode via /proc/self/fd.
func dialDevMuxUnix(ctx context.Context, socketPath string) (net.Conn, error) {
	dir, base, err := splitSocketPath(socketPath)
	if err != nil {
		return nil, err
	}
	dirFD, err := openNoFollowDir(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dirFD)

	fd, err := openNoFollowEntry(dirFD, base)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)

	if err := verifyOwnedSocketFD(fd); err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", fd))
}

func splitSocketPath(socketPath string) (string, string, error) {
	dir, base := filepath.Split(filepath.Clean(socketPath))
	if dir == "" || base == "" || base == "." || base == ".." {
		return "", "", fmt.Errorf("devmux: invalid socket path %q", socketPath)
	}
	return dir, base, nil
}

func openNoFollowDir(dir string) (int, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) {
		return -1, errors.New("devmux: refusing to follow symlink in socket directory")
	}
	return fd, err
}

func openNoFollowEntry(dirFD int, base string) (int, error) {
	fd, err := unix.Openat(dirFD, base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) {
		return -1, errors.New("devmux: refusing to follow symlink at socket path")
	}
	return fd, err
}

func verifyOwnedSocketFD(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return errors.New("devmux: path is not a unix socket")
	}
	if st.Uid != uint32(os.Getuid()) {
		return errors.New("devmux: socket owner mismatch")
	}
	return nil
}
