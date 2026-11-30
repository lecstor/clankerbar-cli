package tempdir

import (
	"os"
	"testing"

	"github.com/lecstor/clankerbar-cli/internal/teststate"
)

// tempdir's tests resolve config state dirs, so they install the binary-wide
// isolation every package that can reach internal/config must (CLA-361).
func TestMain(m *testing.M) { os.Exit(teststate.Isolate(m)) }
