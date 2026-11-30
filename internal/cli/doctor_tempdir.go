package cli

// doctor_tempdir.go — CLA-1047: probe the temp dir a session will actually get
// with a real write.
//
// `df` is not enough on hosts where /tmp is a tmpfs mounted with `usrquota`: the
// filesystem can show free space while the user's own share is exhausted, and
// every session that writes a temporary file then dies with "disk quota
// exceeded". Only a write of the size the daemon actually needs tells the truth,
// so this check writes and removes a probe instead of reading a stat.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/statedir"
)

// sessionTempProbeBytes is the real write doctor uses. 64 MiB covers the
// review worktree's attributes file, the maps builder's scratch and a small
// clone metadata write with room to spare, while staying fast on a healthy disk
// and cheap enough to run on every preflight.
const sessionTempProbeBytes int64 = 64 << 20

// sessionTempProbeTimeout bounds the probe. A wedged NFS mount or a dead tmpfs
// must not hang `clankerbar doctor`: a probe still not finished by then has not
// proven the space exists, so it reports as a WARN like any other failure.
const sessionTempProbeTimeout = 30 * time.Second

// tempProbeTarget is one distinct temp dir sessions will use, with the scopes
// that resolve to it. Deduplicated by dir so one machine pays for one 64 MiB
// write, not one per project/harness pair.
type tempProbeTarget struct {
	dir    string
	source string
	scopes []string
}

// checkSessionTempDir reports whether each distinct session temp dir can take a
// real write. WARN, not FAIL: a machine whose sessions never write much
// temporary data may still run, and the operator owns that judgement — but a
// quota'd /tmp is exactly the failure this check exists to name before a phase
// dies three seconds after its claim.
func checkSessionTempDir(cfg *config.Config, e doctorEnv) []check {
	// A nil seam means a test constructed a partial doctorEnv for another
	// check; defaultDoctorEnv always wires the real probe, so production never
	// skips this.
	if e.tempProbe == nil {
		return nil
	}
	targets, err := sessionTempTargets(cfg, e.goos)
	if err != nil {
		return []check{{
			name:   "session temp dir",
			status: warn,
			detail: "could not resolve the temp dir a session will get: " + err.Error(),
			remedy: "fix the env entry naming TMPDIR, or unset it and let sessions inherit the daemon's environment",
		}}
	}
	out := make([]check, 0, len(targets))
	for _, t := range targets {
		c := check{name: "session temp dir"}
		if len(targets) > 1 && len(t.scopes) > 0 {
			c.name += bracket(t.scopes[0])
		}
		if err := e.tempProbe(t.dir, sessionTempProbeBytes); err != nil {
			c.status = warn
			c.detail = fmt.Sprintf("%s is not writable for the %s session temp probe: %v", t.dir, humanBytes(sessionTempProbeBytes), err)
			c.remedy = "point TMPDIR (in the session env block) at a directory with free space, or clear space/quota on this one - sessions write their own scratch here; the review phase's scratch lives in the state dir (see the daemon scratch dir check)"
		} else {
			c.status = pass
			c.detail = fmt.Sprintf("%s writable: wrote and removed a %s probe (%s)", t.dir, humanBytes(sessionTempProbeBytes), t.source)
		}
		for _, other := range t.scopes[1:] {
			c.info = append(c.info, "also used by "+other)
		}
		out = append(out, c)
	}
	return out
}

// checkDaemonScratch probes the directory the REVIEW PHASES themselves write:
// <state dir>/.clankerbar-tmp/daemon. The session TMPDIR check above answers a
// different question — the directory a SESSION gets — and the incident this
// task fixes was the daemon's own attributes-file write failing while every
// session-side check passed. Only a real write tells the truth; df cannot see a
// usrquota limit.
//
// A state dir that cannot be resolved or opened is checkStateDir's verdict, not
// this one's: returning no check there keeps one root cause to one line.
func checkDaemonScratch(cfg *config.Config, e doctorEnv) []check {
	if e.tempProbe == nil {
		return nil
	}
	stateDir, err := cfg.ResolveStateDir()
	if err != nil {
		return nil
	}
	st, err := statedir.Open(stateDir, cfg.SessionWorkDirs()...)
	if err != nil {
		return nil
	}
	defer st.Close()
	dir, err := st.DaemonTempDir()
	if err != nil {
		return []check{{
			name:   "daemon scratch dir",
			status: warn,
			detail: "could not prepare the daemon's review scratch: " + err.Error(),
			remedy: "clear whatever is in the way under " + stateDir + " - the review phase writes its worktree and attributes file there",
		}}
	}
	c := check{name: "daemon scratch dir"}
	if err := e.tempProbe(dir, sessionTempProbeBytes); err != nil {
		c.status = warn
		c.detail = fmt.Sprintf("%s is not writable for the %s review scratch probe: %v", dir, humanBytes(sessionTempProbeBytes), err)
		c.remedy = "clear space/quota on the filesystem holding " + stateDir + ", or point state_dir at a volume with room - every review phase writes its worktree and attributes file here, and a full quota kills the phase seconds after its claim"
		return []check{c}
	}
	c.status = pass
	c.detail = fmt.Sprintf("%s writable: wrote and removed a %s probe", dir, humanBytes(sessionTempProbeBytes))
	return []check{c}
}

// sessionTempTargets resolves the temp dir for every (project, harness) a run
// will spawn. The directory is the TMPDIR the session env overlay declares, or
// the daemon's own environment when sessions inherit it, or the platform default
// when the allowlist filters TMPDIR out.
func sessionTempTargets(cfg *config.Config, goos string) ([]tempProbeTarget, error) {
	harnesses := cfg.SpawnedHarnesses()
	slugs := []string{""}
	if len(cfg.Projects) > 0 {
		slugs = make([]string, 0, len(cfg.Projects))
		for _, p := range cfg.Projects {
			slugs = append(slugs, p.Slug)
		}
	}

	var out []tempProbeTarget
	byDir := map[string]int{}
	for _, h := range harnesses {
		for _, slug := range slugs {
			dir, source, err := sessionTempDir(cfg, h, slug, goos)
			if err != nil {
				return nil, err
			}
			scope := sessionTempScope(slug, h, len(slugs), len(harnesses))
			if i, found := byDir[dir]; found {
				out[i].scopes = append(out[i].scopes, scope)
				continue
			}
			byDir[dir] = len(out)
			out = append(out, tempProbeTarget{dir: dir, source: source, scopes: []string{scope}})
		}
	}
	return out, nil
}

// sessionTempDir resolves one session's TMPDIR. A DECLARED value is
// authoritative — including an empty one, which makes the child fall back to the
// platform default — because that is exactly what the child receives. Otherwise
// the session either inherits the daemon's environment (whole inheritance, or an
// allowlist that keeps TMPDIR) or gets the platform default because the
// allowlist filters TMPDIR out.
func sessionTempDir(cfg *config.Config, harnessName, slug, goos string) (dir, source string, err error) {
	if v, ok, err := cfg.SessionEnvValue(harnessName, slug, "TMPDIR"); err != nil {
		return "", "", err
	} else if ok {
		if v == "" {
			return platformTempDir(goos), "TMPDIR declared empty in the session env (the session gets the platform default)", nil
		}
		if filepath.IsAbs(v) {
			return v, "TMPDIR declared in the session env", nil
		}
		// A relative TMPDIR resolves against the directory the session runs in,
		// not doctor's cwd.
		return filepath.Join(sessionWorkDir(cfg, slug), v), "TMPDIR declared relative in the session env (resolved against the session workdir)", nil
	}
	if allow := cfg.SessionEnvAllowlist(harnessName, slug); len(allow) == 0 || contains(allow, "TMPDIR") {
		return os.TempDir(), "inherited from the daemon's environment", nil
	}
	return platformTempDir(goos), "the platform default (the session env allowlist filters TMPDIR out)", nil
}

// sessionWorkDir is the directory one (project, harness) session runs in, which
// is what a relative TMPDIR resolves against. An unset workdir means the cwd,
// matching config.absWorkDir everywhere else.
func sessionWorkDir(cfg *config.Config, slug string) string {
	dir := cfg.WorkDir
	for _, p := range cfg.Projects {
		if p.Slug != slug {
			continue
		}
		if p.WorkDir != "" {
			dir = p.WorkDir
		}
		break
	}
	if dir == "" {
		dir = "."
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// sessionTempScope names one (project, harness) pair for the check's labels,
// qualifying only when more than one of the pair is in play.
func sessionTempScope(slug, harnessName string, projects, harnesses int) string {
	var parts []string
	if projects > 1 && slug != "" {
		parts = append(parts, slug)
	}
	if harnesses > 1 {
		parts = append(parts, harnessName)
	}
	if len(parts) == 0 {
		return "the run"
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += ":" + p
	}
	return out
}

// platformTempDir is os.TempDir with TMPDIR excluded: on unix that is /tmp, the
// path a session gets when the allowlist did not pass TMPDIR through. Windows
// keeps os.TempDir, whose TEMP is the platform's own answer.
func platformTempDir(goos string) string {
	if goos == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

// probeSessionTemp writes size real bytes to a fresh file in dir, closes it and
// removes it. A sparse file would not exercise a quota, so the bytes are a real
// buffer written in chunks. The file is removed on every path.
//
// The write runs under a deadline: a hung filesystem must produce a WARN, not a
// doctor that never returns. A timed-out write cannot be cancelled, so the
// goroutine finishes (and removes the file) on its own; doctor has already
// reported the failure by then.
func probeSessionTemp(dir string, size int64) error {
	done := make(chan error, 1)
	go func() { done <- writeSessionTempProbe(dir, size) }()
	select {
	case err := <-done:
		return err
	case <-time.After(sessionTempProbeTimeout):
		return fmt.Errorf("timed out after %s writing a %s probe", sessionTempProbeTimeout, humanBytes(size))
	}
}

func writeSessionTempProbe(dir string, size int64) error {
	f, err := os.CreateTemp(dir, ".clankerbar-doctor-temp-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()

	chunk := bytes.Repeat([]byte("clankerbar-temp-probe\n"), 1<<16)
	for written := int64(0); written < size; {
		n := int64(len(chunk))
		if remaining := size - written; n > remaining {
			n = remaining
		}
		got, werr := f.Write(chunk[:n])
		if werr != nil {
			f.Close()
			return werr
		}
		if got == 0 {
			f.Close()
			return io.ErrShortWrite
		}
		written += int64(got)
	}
	// Sync before close: on a filesystem with delayed allocation the space
	// failure can surface at writeback rather than at Write, and a probe that
	// cannot be flushed has not proven the space exists.
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Remove(name)
}

// humanBytes renders a byte count the way the check's detail reads.
func humanBytes(n int64) string {
	const mib = 1 << 20
	if n%mib == 0 {
		return fmt.Sprintf("%d MiB", n/mib)
	}
	return fmt.Sprintf("%d bytes", n)
}
