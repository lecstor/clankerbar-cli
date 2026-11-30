package supervisor

import (
	"errors"
	"path/filepath"

	"github.com/lecstor/clankerbar-cli/internal/tempdir"
)

// tempDir is the supervisor's own scratch directory: <cache dir>/tmp. The
// close-out's isolated clone is written here, never $TMPDIR (CLA-1047).
func (d *Supervisor) tempDir() (string, error) {
	if d.cacheDir == "" {
		return "", errors.New("supervisor: no cache dir")
	}
	return tempdir.Ensure(filepath.Join(d.cacheDir, "tmp"))
}
