// Package tempdir resolves and prepares the scratch directory the DAEMON writes
// its own temporary files in (CLA-1047).
//
// Before this package, os.CreateTemp("", …) and os.MkdirTemp("", …) meant
// $TMPDIR: a host whose /tmp is a small tmpfs with a per-user quota could fail a
// review phase seconds after the claim ("disk quota exceeded" from a reviewmap
// attributes file), while the session environment's own TMPDIR never reached the
// daemon. The daemon now keeps its scratch beside its state, on the volume it
// already owns and can see, and the loop sweeps it at each iteration boundary.
package tempdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/statedir"
)

// Open prepares the scratch ROOT belonging to cfg's state dir and returns its
// absolute path. It is where a standalone CLI command (`review run`, `review
// map`) writes; the running daemon uses OpenDaemon's subtree instead, so its
// per-drain sweep cannot delete a command's checkout.
//
// The state dir is opened exactly as the loop opens it, so a symlink or
// ownership problem on the way is refused here rather than surfacing later as a
// failed phase.
func Open(cfg *config.Config) (string, error) {
	return openScratch(cfg, (*statedir.Dir).TempDir)
}

// OpenDaemon prepares the daemon-owned scratch subtree under cfg's state dir
// (the one SweepTemp clears at each drain boundary) and returns its absolute
// path. Failing here is a startup failure: a phase that writes scratch would
// fail later, one seam at a time, with an error that names the phase rather
// than the cause.
func OpenDaemon(cfg *config.Config) (string, error) {
	return openScratch(cfg, (*statedir.Dir).DaemonTempDir)
}

func openScratch(cfg *config.Config, at func(*statedir.Dir) (string, error)) (string, error) {
	stateDir, err := cfg.ResolveStateDir()
	if err != nil {
		return "", err
	}
	st, err := statedir.Open(stateDir, cfg.SessionWorkDirs()...)
	if err != nil {
		return "", err
	}
	defer st.Close()
	return at(st)
}

// Ensure prepares dir as a scratch directory and returns it. It exists for the
// supervisor, whose cache dir is its own state rather than a project's state
// dir: the directory is required to be a real directory, never a symlink.
func Ensure(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("temp dir: empty path")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("temp dir %s: %w", dir, err)
	}
	fi, err := os.Lstat(abs)
	switch {
	case err == nil:
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("temp dir %s is a symlink - refusing: the daemon's scratch must stay where it was put", abs)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("temp dir %s is not a directory", abs)
		}
		return abs, nil
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("temp dir %s: %w", abs, err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", fmt.Errorf("temp dir %s: %w", abs, err)
	}
	// MkdirAll resolves symlinks in the prefix and can create through them, so
	// re-check what is actually there rather than trusting the path string.
	fi, err = os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("temp dir %s: %w", abs, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("temp dir %s is not a real directory after creation", abs)
	}
	return abs, nil
}

// Sweep empties the scratch directory and recreates it 0700, for a process that
// wants to clear a crashed predecessor's leftovers. It returns the directory's
// absolute path.
func Sweep(dir string) (string, error) {
	abs, err := Ensure(dir)
	if err != nil {
		return "", err
	}
	if err := os.RemoveAll(abs); err != nil {
		return "", fmt.Errorf("sweep temp dir %s: %w", abs, err)
	}
	return Ensure(abs)
}
