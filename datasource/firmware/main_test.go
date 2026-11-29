package firmware

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps every test in this package away from a real per-user
// workspace: no fallback past TMPDIR, and TMPDIR a fresh directory of its
// own, so a test that reaches the per-user branch without saying where
// builds in that directory, never in the real /tmp/gmfw-<uid>, which a
// stale stamp would empty. A test that wants a base names it.
func TestMain(m *testing.M) {
	tempWorkspaceFallbacks = nil
	dir, err := os.MkdirTemp("/tmp", "fwtest")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("TMPDIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
