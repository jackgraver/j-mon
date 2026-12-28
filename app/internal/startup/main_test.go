package startup

import (
	"os"
	"testing"
)

// The hide rules and mutes of whoever runs the tests must not affect them, nor their
// collector log gain lines from them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "j-mon-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("XDG_CACHE_HOME", dir)
	os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
