package supervisor

// CLA-1047: the supervisor's close-out scratch (<cache dir>/tmp) is swept at
// every start, so a crashed predecessor's clone halves do not accumulate. The
// sweep is destructive, so the test pins both halves: the leftover is gone, and
// the recreated directory is 0700 rather than inheriting the old mode.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSuperviseSweepsItsScratchAtStartup(t *testing.T) {
	cacheDir := t.TempDir()
	scratch := filepath.Join(cacheDir, "tmp")
	leftover := filepath.Join(scratch, "crashed-closeout", "clone")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "ref"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(scratch, 0o755); err != nil {
		t.Fatal(err)
	}

	plane := &fakePlane{}
	plane.set([]RosterEntry{stopEntry("daemon-one")})
	srv := plane.serve(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runSupervise(ctx, testOptions(t, cacheDir, srv))

	waitFor(t, 5*time.Second, "the supervisor to clear its scratch", func() bool {
		_, err := os.Stat(filepath.Join(scratch, "crashed-closeout"))
		return errors.Is(err, os.ErrNotExist)
	})
	fi, err := os.Lstat(scratch)
	if err != nil {
		t.Fatalf("scratch dir missing after the sweep: %v", err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("recreated scratch dir mode = %04o, want 0700", fi.Mode().Perm())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Supervise: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Supervise did not return after the context was cancelled")
	}
}
