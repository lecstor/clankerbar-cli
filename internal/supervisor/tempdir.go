package supervisor

import (
	"errors"
	"path/filepath"

	"github.com/lecstor/clankerbar-cli/internal/tempdir"
)

// tempDirPath is where the supervisor's scratch lives: <cache dir>/tmp.
func (d *Supervisor) tempDirPath() string {
	return filepath.Join(d.cacheDir, "tmp")
}

// tempDir prepares the supervisor's own scratch directory. The close-out's
// isolated clone is written here, never $TMPDIR (CLA-1047).
func (d *Supervisor) tempDir() (string, error) {
	if d.cacheDir == "" {
		return "", errors.New("supervisor: no cache dir")
	}
	return tempdir.Ensure(d.tempDirPath())
}
