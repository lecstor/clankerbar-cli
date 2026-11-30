package tempdir

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lecstor/clankerbar-cli/internal/config"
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
	if want := filepath.Join(stateDir, "tmp"); got != want {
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
