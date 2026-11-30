package tempdir

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/statedir"
)

func TestOpenCreatesTheScratchDirUnderTheStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := &config.Config{WorkDir: t.TempDir()}

	got, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stateDir, err := cfg.ResolveStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(stateDir, statedir.TempDirName); got != want {
		t.Errorf("Open = %q, want %q", got, want)
	}
	fi, err := os.Lstat(got)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("scratch dir mode = %04o, want a 0700 directory", fi.Mode().Perm())
	}
}

// OpenDaemon returns the subtree the daemon sweeps, under the scratch root the
// CLI commands use.
func TestOpenDaemonReturnsTheDaemonSubtree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := &config.Config{WorkDir: t.TempDir()}

	got, err := OpenDaemon(cfg)
	if err != nil {
		t.Fatalf("OpenDaemon: %v", err)
	}
	stateDir, err := cfg.ResolveStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(stateDir, statedir.TempDirName, statedir.DaemonTempName); got != want {
		t.Errorf("OpenDaemon = %q, want %q", got, want)
	}
	if root, err := Open(cfg); err != nil || filepath.Dir(got) != root {
		t.Errorf("daemon scratch %q is not under the scratch root %q (%v)", got, root, err)
	}
}

// Sweep removes a crashed predecessor's leftovers and recreates the directory
// 0700, so the next process starts clean rather than inheriting the old mode.
func TestSweepRemovesLeftoversAndRecreatesOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scratch")
	if err := os.MkdirAll(filepath.Join(dir, "nested", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clone-half"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := Sweep(dir)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got != dir {
		t.Errorf("Sweep = %q, want %q", got, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("scratch dir missing after sweep: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("scratch dir still holds %d entries after sweep", len(entries))
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("recreated scratch dir mode = %04o, want 0700", fi.Mode().Perm())
	}
}

// A symlink at the path is refused, and its target is not touched: the sweep
// deletes the link, never what it points at.
func TestSweepRefusesASymlink(t *testing.T) {
	parent := t.TempDir()
	target := t.TempDir()
	victim := filepath.Join(target, "keep")
	if err := os.WriteFile(victim, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "scratch")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if _, err := Sweep(link); err == nil {
		t.Fatal("Sweep followed a symlink")
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "keep me" {
		t.Errorf("the symlink target was touched: %q, %v", b, err)
	}
	if fi, err := os.Lstat(link); err != nil {
		t.Error(err)
	} else if fi.Mode()&os.ModeSymlink == 0 {
		t.Error("Sweep replaced the symlink instead of refusing it")
	}
}

func TestEnsureCreatesAndReuses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scratch")
	got, err := Ensure(dir)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got != dir {
		t.Errorf("Ensure = %q, want %q", got, dir)
	}
	if again, err := Ensure(dir); err != nil || again != dir {
		t.Errorf("second Ensure = %q, %v; want %q, nil", again, err, dir)
	}
}

func TestEnsureRefusesASymlink(t *testing.T) {
	parent := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(parent, "scratch")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(link); err == nil {
		t.Fatal("Ensure followed a symlink")
	}
	if _, err := os.Lstat(target); err != nil {
		t.Errorf("the symlink target was touched: %v", err)
	}
}

func TestEnsureRefusesAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scratch")
	if err := os.WriteFile(path, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(path); err == nil {
		t.Fatal("Ensure accepted a regular file")
	}
}

func TestEnsureRefusesAnEmptyPath(t *testing.T) {
	if _, err := Ensure(""); err == nil {
		t.Fatal("Ensure accepted an empty path")
	}
}
