package watchd_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/Buttars/kybern/internal/testrepo"
)

// TestMain sets the environment once for the package, so the crash tests
// can run their cases in parallel: t.Setenv rules out t.Parallel.
func TestMain(m *testing.M) {
	dir, err := testrepo.ShareEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
