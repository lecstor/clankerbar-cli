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

	"github.com/lecstor/clankerbar-cli/internal/config"
)

// sessionTempProbeBytes is the real write doctor uses. 64 MiB covers the
// review worktree's attributes file, the maps builder's scratch and a small
// clone metadata write with room to spare, while staying fast on a healthy disk
// and cheap enough to run on every preflight.
const sessionTempProbeBytes int64 = 64 << 20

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
			c.remedy = "point TMPDIR (in the session env block) at a directory with free space, or clear space/quota on this one — a review phase writes scratch here before its session starts"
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

// sessionTempDir resolves one session's TMPDIR. The declaration wins; otherwise
// the session either inherits the daemon's environment (whole inheritance, or an
// allowlist that keeps TMPDIR) or gets the platform default because the
// allowlist filters TMPDIR out.
func sessionTempDir(cfg *config.Config, harnessName, slug, goos string) (dir, source string, err error) {
	if v, ok, err := cfg.SessionEnvValue(harnessName, slug, "TMPDIR"); err != nil {
		return "", "", err
	} else if ok && v != "" {
		return v, "TMPDIR declared in the session env", nil
	}
	if allow := cfg.SessionEnvAllowlist(harnessName, slug); len(allow) == 0 || contains(allow, "TMPDIR") {
		return os.TempDir(), "inherited from the daemon's environment", nil
	}
	return platformTempDir(goos), "the platform default (the session env allowlist filters TMPDIR out)", nil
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
func probeSessionTemp(dir string, size int64) error {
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
