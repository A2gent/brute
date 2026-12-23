package integrationtools

import (
	"os"
	"testing"

	"github.com/A2gent/brute/internal/heavyslot"
)

func TestMain(m *testing.M) {
	if err := os.Setenv(heavyslot.DirEnv, "off"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
