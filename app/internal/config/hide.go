package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// HideRules say which services to leave out: service names, in which * and ?
// match as in a shell.
type HideRules []string

// Match returns the first rule that covers the service, or "".
func (r HideRules) Match(service string) string {
	for _, rule := range r {
		if ok, _ := path.Match(rule, service); ok {
			return rule
		}
	}
	return ""
}

// Except is a test for whether a service is hidden, other than those named:
// asking for a service by name is asking to see it.
func (r HideRules) Except(named ...string) func(service string) bool {
	return func(service string) bool { return !slices.Contains(named, service) && r.Match(service) != "" }
}

// HidePath is the rules file: $XDG_CONFIG_HOME/j-mon/hide, or
// ~/.config/j-mon/hide.
func HidePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "j-mon", "hide"), nil
}

// LoadHide reads the rules, one to a line with # starting a comment. There
// are none if there is no file.
func LoadHide() (HideRules, error) {
	lines, file, err := readHide()
	if err != nil {
		return nil, err
	}
	var rules HideRules
	for i, line := range lines {
		rule := ruleOf(line)
		if rule == "" {
			continue
		}
		if err := checkRule(rule); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", file, i+1, err)
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// AddHide adds the rules that are not there yet.
func AddHide(rules ...string) error {
	for _, rule := range rules {
		if err := checkRule(rule); err != nil {
			return err
		}
	}
	lines, file, err := readHide()
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if !slices.ContainsFunc(lines, func(line string) bool { return ruleOf(line) == rule }) {
			lines = append(lines, rule)
		}
	}
	return writeHide(file, lines)
}

// RemoveHide removes rules, keeping the rest of the file as it is.
func RemoveHide(rules ...string) error {
	current, err := LoadHide()
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if slices.Contains(current, rule) {
			continue
		}
		if by := current.Match(rule); by != "" {
			return fmt.Errorf("%q has no rule of its own; %q hides it", rule, by)
		}
		return fmt.Errorf("no rule %q", rule)
	}
	lines, file, err := readHide()
	if err != nil {
		return err
	}
	return writeHide(file, slices.DeleteFunc(lines, func(line string) bool { return slices.Contains(rules, ruleOf(line)) }))
}

func ruleOf(line string) string {
	rule, _, _ := strings.Cut(line, "#")
	return strings.TrimSpace(rule)
}

func checkRule(rule string) error {
	if _, err := path.Match(rule, ""); err != nil || rule == "" || strings.ContainsAny(rule, "# \t\n") {
		return fmt.Errorf("bad rule %q: want a service name, in which * and ? may be used", rule)
	}
	return nil
}

func readHide() (lines []string, file string, err error) {
	if file, err = HidePath(); err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, file, nil
	}
	if text := strings.TrimRight(string(data), "\n"); text != "" {
		lines = strings.Split(text, "\n")
	}
	return lines, file, err
}

func writeHide(file string, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	text := strings.Join(lines, "\n")
	if text != "" {
		text += "\n"
	}
	return os.WriteFile(file, []byte(text), 0o644)
}
