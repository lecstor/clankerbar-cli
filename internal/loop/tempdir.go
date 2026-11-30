package loop

import (
	"fmt"
	"log"

	"github.com/lecstor/clankerbar-cli/internal/tempdir"
)

// tempDir is the daemon-owned scratch directory (CLA-1047): <state
// dir>/.clankerbar-tmp/daemon when Run has opened the state dir, or the same
// path prepared from the config for a caller that drives a phase without Run
// (tests, and any future entry point that opens the state dir itself). It never
// falls back to os.TempDir: $TMPDIR is host state the daemon does not control,
// and a quota there must not fail a review at an internal seam.
func (d *Driver) tempDir() (string, error) {
	if d.state != nil {
		return d.state.DaemonTempDir()
	}
	return tempdir.OpenDaemon(d.cfg)
}

// sweepTemp clears the daemon's scratch directory at an iteration boundary. A
// failed sweep is logged and otherwise ignored: a stale worktree costs disk, and
// failing the run over it would turn housekeeping into a phase seam.
func (d *Driver) sweepTemp() {
	if d.state == nil {
		return
	}
	if err := d.state.SweepTemp(); err != nil {
		log.Printf("could not sweep the daemon's temp dir: %v", err)
	}
}

// prepareTempDir creates the daemon's scratch directory at startup and clears
// whatever a previous, crashed run left in it. Failing here is a startup
// failure: every phase that writes scratch would fail later, one seam at a
// time, with an error that names the phase rather than the cause.
func (d *Driver) prepareTempDir() error {
	if d.state == nil {
		return nil
	}
	if _, err := d.state.DaemonTempDir(); err != nil {
		return fmt.Errorf("prepare the daemon's temp dir: %w", err)
	}
	d.sweepTemp()
	return nil
}
