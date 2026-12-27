package startup

import (
	"os"
	"testing"
)

// The hide rules of whoever runs the tests must not affect them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "j-mon-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
