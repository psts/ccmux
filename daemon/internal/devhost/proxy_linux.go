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

// dialDevMuxUnix opens socketPath without following symlinks in any path
// component (via openat2 RESOLVE_NO_SYMLINKS, falling back to O_NOFOLLOW on
// parent dir and final entry on older kernels), verifies the target is a Unix
// domain socket owned by the current user, and dials the pinned inode via
// /proc/self/fd.
func dialDevMuxUnix(ctx context.Context, socketPath string) (net.Conn, error) {
	clean, dir, base, err := splitSocketPath(socketPath)
	if err != nil {
		return nil, err
	}
	fd, err := openNoFollowSocket(clean, dir, base)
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

func splitSocketPath(socketPath string) (clean, dir, base string, err error) {
	clean = filepath.Clean(socketPath)
	dir = filepath.Dir(clean)
	base = filepath.Base(clean)
	if !filepath.IsAbs(clean) || dir == "" || base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", "", "", fmt.Errorf("devmux: invalid socket path %q", socketPath)
	}
	return clean, dir, base, nil
}

func openNoFollowSocket(clean, dir, base string) (int, error) {
	how := &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, clean, how)
	if err == nil {
		return fd, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return -1, errors.New("devmux: refusing to follow symlink in socket path")
	}
	if !errors.Is(err, unix.ENOSYS) {
		return -1, err
	}
	return openNoFollowFallback(dir, base)
}

func openNoFollowFallback(dir, base string) (int, error) {
	dirFD, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return -1, errors.New("devmux: refusing to follow symlink in socket directory")
		}
		return -1, err
	}
	defer unix.Close(dirFD)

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
