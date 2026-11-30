package tempdir

// CLA-1047 is a class fix, not a one-line fix: every daemon-side call that let
// os.CreateTemp/os.MkdirTemp pick $TMPDIR had the same failure mode. This test
// enforces the class mechanically, so a future call site cannot quietly
// reintroduce it.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// implicitTempCall lists the call shapes that reach $TMPDIR implicitly:
// os.CreateTemp("") and os.MkdirTemp("") take the process environment, and
// os.TempDir() names it outright. A call that passes a directory is fine — it is
// an explicit choice, and the two daemon-side ones (the credential store and the
// hook's sequence file) write atomically in the directory they own.
var implicitTempCalls = map[string]bool{
	"os.CreateTemp": true,
	"os.MkdirTemp":  true,
	"os.TempDir":    true,
}

// tempCallExemptions are files that are not daemon-side. internal/teststate is
// the test binary's own isolation helper: it must create a fresh directory
// OUTSIDE the state home before it can point XDG_STATE_HOME at one, so $TMPDIR
// is the correct base there.
var tempCallExemptions = map[string]string{
	filepath.Join("internal", "teststate", "teststate.go"): "test-only isolation helper: it creates the fake state home before overriding TMPDIR",
	filepath.Join("internal", "cli", "doctor_tempdir.go"):   "doctor's subject IS the temp dir a session gets; it must name os.TempDir to probe it",
}

func TestDaemonTempCallsNeverReachTMPDIRImplicitly(t *testing.T) {
	root := moduleRoot(t)
	var violations []string
	for _, tree := range []string{"internal", "cmd"} {
		dir := filepath.Join(root, tree)
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if _, exempt := tempCallExemptions[rel]; exempt {
				return nil
			}
			violations = append(violations, scanFile(t, path, rel)...)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Errorf("daemon-side code still lets the OS pick the temp dir (CLA-1047). Pass the daemon's own scratch dir — statedir.Dir.TempDir from an opened state dir, tempdir.Open from a config, or tempdir.Ensure for the supervisor — never \"\" or os.TempDir:\n\t%s",
			strings.Join(violations, "\n\t"))
	}
}

// scanFile reports each offending call in one file as "path:line: why".
func scanFile(t *testing.T, path, rel string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "os" {
			return true
		}
		name := "os." + sel.Sel.Name
		if !implicitTempCalls[name] {
			return true
		}
		why := ""
		switch name {
		case "os.TempDir":
			why = "names the process temp dir"
		default:
			if len(call.Args) == 0 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true // an explicit directory: not this test's concern
			}
			if strings.Trim(lit.Value, `"`) != "" {
				return true
			}
			why = "passes an empty dir, so it lands in $TMPDIR"
		}
		out = append(out, rel+":"+strconv.Itoa(fset.Position(call.Pos()).Line)+": "+name+" "+why)
		return true
	})
	return out
}

// moduleRoot walks up from the test binary's cwd to the directory holding go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod above %s", dir)
		}
		dir = parent
	}
}
