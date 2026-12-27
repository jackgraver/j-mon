package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHideRules(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if rules, err := LoadHide(); err != nil || len(rules) != 0 {
		t.Fatalf("with no file: %v, %v", rules, err)
	}

	file := filepath.Join(dir, "j-mon", "hide")
	if err := AddHide("do-agent"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("# DigitalOcean\ndo-agent # metrics\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AddHide("do-agent", "backup-*"); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadHide()
	if err != nil || !slices.Equal(rules, HideRules{"do-agent", "backup-*"}) {
		t.Fatalf("rules = %q, %v", rules, err)
	}

	hides := rules.Except("backup-db")
	for name, want := range map[string]bool{"do-agent": true, "backup-web": true, "backup-db": false, "backend": false} {
		if hides(name) != want {
			t.Errorf("hides(%q) = %v, want %v", name, !want, want)
		}
	}

	if err := RemoveHide("backup-web"); err == nil || !strings.Contains(err.Error(), `"backup-*" hides it`) {
		t.Errorf("removing a service only a pattern hides: %v", err)
	}
	if err := RemoveHide("do-agent"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(file); string(data) != "# DigitalOcean\nbackup-*\n" {
		t.Errorf("file = %q", data)
	}

	for _, bad := range []string{"", "[", "a b", "#x"} {
		if AddHide(bad) == nil {
			t.Errorf("AddHide(%q) worked", bad)
		}
	}
}
