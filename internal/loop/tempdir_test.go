package loop

// CLA-1047: the daemon's scratch sweep is destructive, so these tests pin the
// two boundaries it must respect. A crashed run's leftovers are cleared at
// startup; a live phase's scratch survives until the drain ends, because a
// sweep in the middle of a phase deletes the worktree or attributes file the
// phase is still using.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lecstor/clankerbar-cli/internal/backlog"
	"github.com/lecstor/clankerbar-cli/internal/statedir"
	"github.com/lecstor/clankerbar-cli/internal/tempdir"
)

// prepareTempDir runs before the first phase, so whatever a crashed predecessor
// left in the daemon's scratch subtree is gone before a session can collide
// with it.
func TestPrepareTempDirClearsACrashedRunsLeftover(t *testing.T) {
	d, _ := phaseDriver(t, &fakeAdapter{}, twoPhases())
	dir, err := d.tempDir()
	if err != nil {
		t.Fatalf("tempDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reviewmap-attrs-stale"), []byte("attrs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "clankerbar-review-stale", "worktree"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := d.prepareTempDir(); err != nil {
		t.Fatalf("prepareTempDir: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("scratch dir missing after prepare: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("prepareTempDir left a crashed run's scratch behind: %v", names)
	}
}

// The scratch sweep runs at the DRAIN boundary, never inside a phase: a file the
// phase wrote is still there when the phase ends, and gone by the time the next
// iteration polls.
func TestRunSweepsScratchAfterTheDrainNotDuringIt(t *testing.T) {
	cfg := fastCfg()
	cfg.StateDir = t.TempDir()
	cfg.MaxIterations = 2

	dir, err := tempdir.OpenDaemon(cfg)
	if err != nil {
		t.Fatalf("prepare daemon scratch: %v", err)
	}
	// Planted BEFORE the run, so the startup sweep is what must remove it.
	if err := os.WriteFile(filepath.Join(dir, "pre-run-leftover"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	const liveName = "phase-live-scratch"

	var survivedPhase, sweptAtBoundary bool

	h := &hookedAdapter{fakeAdapter: fakeAdapter{steps: []invokeStep{{res: okResult(0, 0)}}}}
	h.onInvoke = func(_ int, _ context.Context) {
		// The phase writes its scratch mid-session; it must still be there at the
		// end of the phase, which is the whole point of sweeping at the boundary.
		live := filepath.Join(dir, liveName)
		if err := os.WriteFile(live, []byte("in use"), 0o600); err != nil {
			t.Errorf("write the phase's scratch: %v", err)
			return
		}
		if _, err := os.Stat(live); err != nil {
			t.Errorf("the phase's scratch vanished mid-phase: %v", err)
			return
		}
		survivedPhase = true
	}

	p := &fakePoller{sum: backlog.Summary{Ready: 1, Claimable: 1}}
	p.onCall = func(i int) {
		if i != 1 {
			return
		}
		// The first drain has ended (and swept) by the time the second
		// iteration polls; the phase's file must be gone already.
		if _, err := os.Stat(filepath.Join(dir, liveName)); errors.Is(err, os.ErrNotExist) {
			sweptAtBoundary = true
		}
	}

	d := NewMulti(cfg, h, []Target{{Poller: p, Releaser: &fakeReleaser{}}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if !survivedPhase {
		t.Error("the phase never observed its own scratch; the fixture did not exercise a live phase")
	}
	if !sweptAtBoundary {
		t.Error("the drain's scratch was still present at the next iteration poll; the sweep did not run at the drain boundary")
	}
	for _, name := range []string{"pre-run-leftover", liveName} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the run (stat err = %v); the daemon's scratch must be swept", name, err)
		}
	}
	// The scratch subtree itself is recreated, not left missing: the next
	// iteration's phases must find a place to write.
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		t.Errorf("daemon scratch dir after the run: %v, %v", fi, err)
	}
}

// The daemon-local name is the subtree SweepTemp owns; a test that reaches for
// the other spelling would be pinning a directory the sweep no longer clears.
func TestDaemonScratchIsNotTheScratchRoot(t *testing.T) {
	cfg := fastCfg()
	cfg.StateDir = t.TempDir()
	root, err := tempdir.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	daemon, err := tempdir.OpenDaemon(cfg)
	if err != nil {
		t.Fatalf("OpenDaemon: %v", err)
	}
	if filepath.Dir(daemon) != root || filepath.Base(daemon) != statedir.DaemonTempName {
		t.Errorf("daemon scratch %q is not the %s subtree of the scratch root %q", daemon, statedir.DaemonTempName, root)
	}
}
