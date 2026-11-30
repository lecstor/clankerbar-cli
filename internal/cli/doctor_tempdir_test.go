package cli

// CLA-1047: doctor's session temp-dir check writes a real probe, because `df`
// does not show a usrquota limit — only a write does.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/statedir"
)

func tempDirCheckEnv(probe func(string, int64) error) doctorEnv {
	e := okEnv()
	e.tempProbe = probe
	return e
}

func TestSessionTempDirProbesTheDeclaredDir(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Harness: "claude",
		Env:     config.EnvMap{"TMPDIR": {Literal: dir}},
	}

	var gotDir string
	var gotSize int64
	checks := checkSessionTempDir(cfg, tempDirCheckEnv(func(d string, size int64) error {
		gotDir, gotSize = d, size
		return nil
	}))
	if len(checks) != 1 {
		t.Fatalf("checks = %v, want one for the single session scope", names(checks))
	}
	c := checks[0]
	if c.status != pass {
		t.Errorf("status = %v, want pass (%s)", c.status, c.detail)
	}
	if gotDir != dir {
		t.Errorf("probed %q, want the session's declared TMPDIR %q", gotDir, dir)
	}
	if gotSize != sessionTempProbeBytes {
		t.Errorf("probe size = %d, want %d", gotSize, sessionTempProbeBytes)
	}
	if !strings.Contains(c.detail, dir) {
		t.Errorf("detail = %q, want it to name the probed dir", c.detail)
	}
}

// The whole point of a real write: a quota'd dir can report free space and still
// refuse. A probe error is a WARN that names the dir and the remedy.
func TestSessionTempDirProbeFailureWarns(t *testing.T) {
	cfg := &config.Config{
		Harness: "claude",
		Env:     config.EnvMap{"TMPDIR": {Literal: "/quota'd/tmp"}},
	}
	checks := checkSessionTempDir(cfg, tempDirCheckEnv(func(string, int64) error {
		return os.ErrPermission
	}))
	if len(checks) != 1 || checks[0].status != warn {
		t.Fatalf("checks = %+v, want one WARN", checks)
	}
	c := checks[0]
	if !strings.Contains(c.detail, "/quota'd/tmp") {
		t.Errorf("detail = %q, want the failing dir named", c.detail)
	}
	if !strings.Contains(c.remedy, "TMPDIR") {
		t.Errorf("remedy = %q, want it to name the knob", c.remedy)
	}
}

// The real probe against a directory the process cannot write: the check must
// WARN with the OS's reason, not PASS on "creatable" the way a stat would.
func TestSessionTempDirUnwritableWarns(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the permission bits this test relies on")
	}
	dir := filepath.Join(t.TempDir(), "unwritable")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	cfg := &config.Config{
		Harness: "claude",
		Env:     config.EnvMap{"TMPDIR": {Literal: dir}},
	}
	checks := checkSessionTempDir(cfg, tempDirCheckEnv(probeSessionTemp))
	if len(checks) != 1 || checks[0].status != warn {
		t.Fatalf("checks = %+v, want one WARN for an unwritable temp dir", checks)
	}
	if !strings.Contains(checks[0].detail, dir) {
		t.Errorf("detail = %q, want the unwritable dir named", checks[0].detail)
	}
}

// The probe writes real bytes and removes its file, so repeated preflights do
// not accumulate anything.
func TestProbeSessionTempWritesAndRemoves(t *testing.T) {
	dir := t.TempDir()
	if err := probeSessionTemp(dir, 1<<20); err != nil {
		t.Fatalf("probeSessionTemp: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("probe left %d entries behind", len(entries))
	}
}

// Two projects declaring the same TMPDIR get ONE probe, not one 64 MiB write
// each; distinct dirs get their own check.
func TestSessionTempDirDedupesByDirectory(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Harness: "claude",
		Projects: []config.Project{
			{Slug: "one", Env: config.EnvMap{"TMPDIR": {Literal: dir}}},
			{Slug: "two", Env: config.EnvMap{"TMPDIR": {Literal: dir}}},
		},
	}
	probes := 0
	checks := checkSessionTempDir(cfg, tempDirCheckEnv(func(string, int64) error {
		probes++
		return nil
	}))
	if probes != 1 {
		t.Errorf("probed %d times for one physical dir, want 1", probes)
	}
	if len(checks) != 1 {
		t.Fatalf("checks = %v, want one for one dir", names(checks))
	}
	if len(checks[0].info) != 1 || !strings.Contains(checks[0].info[0], "two") {
		t.Errorf("info = %v, want the second scope named", checks[0].info)
	}
}

// A session whose allowlist filters TMPDIR out does not get the daemon's
// TMPDIR; the check must probe the platform default, not the daemon's own.
func TestSessionTempDirHonoursTheAllowlist(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "daemon-tmp"))

	cfg := &config.Config{
		Harness:      "claude",
		EnvAllowlist: []string{"HOME", "PATH", "CLANKERBAR_API_KEY"},
	}
	var got string
	checkSessionTempDir(cfg, tempDirCheckEnv(func(d string, _ int64) error {
		got = d
		return nil
	}))
	if got != "/tmp" {
		t.Errorf("probed %q, want /tmp when the allowlist filters TMPDIR out", got)
	}

	cfg.EnvAllowlist = append(cfg.EnvAllowlist, "TMPDIR")
	checkSessionTempDir(cfg, tempDirCheckEnv(func(d string, _ int64) error {
		got = d
		return nil
	}))
	if got != os.Getenv("TMPDIR") {
		t.Errorf("probed %q, want the daemon's TMPDIR when the allowlist keeps it", got)
	}
}

// The check is wired into the full preflight, not just callable in isolation.
func TestDoctorChecksIncludeTheSessionTempProbe(t *testing.T) {
	e := okEnv()
	e.tempProbe = func(string, int64) error { return os.ErrPermission }
	c := find(t, doctorChecks(context.Background(), validCfg(t), e), "session temp dir")
	if c.status != warn {
		t.Errorf("status = %v, want WARN from the failing probe (%s)", c.status, c.detail)
	}
}

// The daemon's review scratch is a DIFFERENT directory from the session TMPDIR,
// and it is the one the original incident filled: doctor must probe it too.
func TestDaemonScratchProbesTheReviewScratch(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := &config.Config{Harness: "claude", WorkDir: t.TempDir()}

	var gotDir string
	var gotSize int64
	checks := checkDaemonScratch(cfg, tempDirCheckEnv(func(d string, size int64) error {
		gotDir, gotSize = d, size
		return nil
	}))
	if len(checks) != 1 || checks[0].status != pass {
		t.Fatalf("checks = %+v, want one PASS", checks)
	}
	stateDir, err := cfg.ResolveStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(stateDir, statedir.TempDirName, statedir.DaemonTempName); gotDir != want {
		t.Errorf("probed %q, want the daemon's review scratch %q", gotDir, want)
	}
	if gotSize != sessionTempProbeBytes {
		t.Errorf("probe size = %d, want %d", gotSize, sessionTempProbeBytes)
	}
}

// A full or quota'd state-dir volume passes df and the old one-byte write; only
// the real probe catches it, and its failure is a WARN naming the directory.
func TestDaemonScratchProbeFailureWarns(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := &config.Config{Harness: "claude", WorkDir: t.TempDir()}

	checks := checkDaemonScratch(cfg, tempDirCheckEnv(func(string, int64) error {
		return os.ErrPermission
	}))
	if len(checks) != 1 || checks[0].status != warn {
		t.Fatalf("checks = %+v, want one WARN", checks)
	}
	c := checks[0]
	if !strings.Contains(c.detail, statedir.DaemonTempName) {
		t.Errorf("detail = %q, want it to name the scratch dir", c.detail)
	}
	if !strings.Contains(c.remedy, "state_dir") {
		t.Errorf("remedy = %q, want it to name the knob", c.remedy)
	}
}

// A DECLARED empty TMPDIR is what the child gets: the harness then falls back to
// the platform default, and the probe must answer about that, not about the
// daemon's inherited environment.
func TestSessionTempDirTreatsADeclaredEmptyValueAsAuthoritative(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cfg := &config.Config{
		Harness: "claude",
		Env:     config.EnvMap{"TMPDIR": {Literal: ""}},
	}
	var got string
	checkSessionTempDir(cfg, tempDirCheckEnv(func(d string, _ int64) error {
		got = d
		return nil
	}))
	if got != "/tmp" {
		t.Errorf("probed %q, want /tmp (the platform default an empty TMPDIR gives the child)", got)
	}
}

// A relative TMPDIR resolves against the directory the session runs in, not
// doctor's own cwd.
func TestSessionTempDirResolvesARelativeValueAgainstTheSessionWorkdir(t *testing.T) {
	workdir := t.TempDir()
	cfg := &config.Config{
		Harness: "claude",
		WorkDir: workdir,
		Env:     config.EnvMap{"TMPDIR": {Literal: "scratch"}},
	}
	var got string
	checkSessionTempDir(cfg, tempDirCheckEnv(func(d string, _ int64) error {
		got = d
		return nil
	}))
	if want := filepath.Join(workdir, "scratch"); got != want {
		t.Errorf("probed %q, want %q resolved against the session workdir", got, want)
	}
}
