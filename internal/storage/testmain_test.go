package storage

import (
	"os"
	"testing"
)

// Tests run by an agent that is itself a host child inherit the child-runtime
// marker, which disables built-in job seeding these tests rely on.
func TestMain(m *testing.M) {
	_ = os.Unsetenv(ChildRuntimeEnv)
	os.Exit(m.Run())
}
