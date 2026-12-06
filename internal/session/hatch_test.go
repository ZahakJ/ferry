package session

import (
	"testing"

	"github.com/ZahakJ/ferry/internal/policy"
)

// allowClassical turns on the --allow-classical escape hatch for one test,
// for the tests that prove interoperation with an older ferry.
func allowClassical(t *testing.T) {
	t.Helper()
	policy.SetAllowClassical(true)
	t.Cleanup(func() { policy.SetAllowClassical(false) })
}
