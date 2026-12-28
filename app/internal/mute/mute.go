// Package mute keeps known problems out of `j-mon problems` for a while.
//
// A problem is muted by the handle it was last shown with. Looking it up
// among those lately shown, which are kept in a cache file, spares `mute`
// from pulling and reading logs again to learn what the handle stood for.
package mute

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/problems"
)

// shownFor is how long after it was last shown a problem can be muted.
const shownFor = 7 * 24 * time.Hour

// Shown is a problem as `problems` last showed it.
type Shown struct {
	ID       string    `json:"id"`
	Host     string    `json:"host"`
	Subject  string    `json:"subject"`
	Detail   string    `json:"detail"`
	Critical bool      `json:"critical"`
	At       time.Time `json:"at"`
}

func (s *Shown) Handle() string { return problems.Handle(s.ID) }

// Mute is a muted problem, as it was when it was muted.
type Mute struct {
	Shown
	// Until is when the mute ends, or zero if it never does.
	Until time.Time `json:"until,omitzero"`
}

func (m *Mute) active(now time.Time) bool { return m.Until.IsZero() || now.Before(m.Until) }

// covers reports whether the mute applies to p, which it stops doing if p has
// turned critical since.
func (m *Mute) covers(p *problems.Problem) bool {
	return m.ID == p.ID && (m.Critical || p.Severity != grade.Crit)
}

// Apply moves the muted problems of r from Problems to Muted.
func Apply(r *problems.Report, mutes []Mute) {
	var rest []problems.Problem
	for _, p := range r.Problems {
		if slices.ContainsFunc(mutes, func(m Mute) bool { return m.covers(&p) }) {
			r.Muted = append(r.Muted, p)
		} else {
			rest = append(rest, p)
		}
	}
	r.Problems = rest
}

// Path is the file of mutes: $XDG_CONFIG_HOME/j-mon/mutes.json, or
// ~/.config/j-mon/mutes.json.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "j-mon", "mutes.json"), err
}

func shownPath() (string, error) {
	dir, err := os.UserCacheDir()
	return filepath.Join(dir, "j-mon", "problems.json"), err
}

// Load returns the mutes that have not ended, the next to end first.
func Load(now time.Time) ([]Mute, error) {
	mutes, err := read[Mute](Path())
	mutes = slices.DeleteFunc(mutes, func(m Mute) bool { return !m.active(now) })
	slices.SortStableFunc(mutes, func(a, b Mute) int {
		if a.Until.IsZero() != b.Until.IsZero() {
			if a.Until.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(a.Until.Compare(b.Until), cmp.Compare(a.ID, b.ID))
	})
	return mutes, err
}

// Remember records the problems shown, so that they can be muted. Earlier
// ones stay for a while, as a later run may not have looked for them.
func Remember(r *problems.Report, now time.Time) error {
	if len(r.Problems)+len(r.Muted) == 0 {
		return nil
	}
	shown, err := loadShown(now)
	if err != nil {
		// It is only a cache: a damaged one is replaced.
		shown = nil
	}
	for _, p := range slices.Concat(r.Problems, r.Muted) {
		shown = slices.DeleteFunc(shown, func(s Shown) bool { return s.ID == p.ID })
		shown = append(shown, Shown{
			ID: p.ID, Host: p.Host, Subject: p.Subject, Detail: p.Detail,
			Critical: p.Severity == grade.Crit, At: now,
		})
	}
	return write(shown)(shownPath())
}

func loadShown(now time.Time) ([]Shown, error) {
	shown, err := read[Shown](shownPath())
	return slices.DeleteFunc(shown, func(s Shown) bool { return now.Sub(s.At) > shownFor }), err
}

// Add mutes the problems named, by handle or ID, until then, or for good if
// it is zero. One already muted is muted anew.
func Add(now, until time.Time, names ...string) ([]Mute, error) {
	mutes, err := Load(now)
	if err != nil {
		return nil, err
	}
	known, err := loadShown(now)
	if err != nil {
		return nil, err
	}
	for _, m := range mutes {
		if !slices.ContainsFunc(known, func(s Shown) bool { return s.ID == m.ID }) {
			known = append(known, m.Shown)
		}
	}
	var added []Mute
	for _, name := range names {
		found, err := find(known, name)
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, fmt.Errorf("no problem %q was shown lately; \"j-mon problems\" lists them with their IDs", name)
		}
		if slices.ContainsFunc(added, func(m Mute) bool { return m.ID == found.ID }) {
			continue
		}
		added = append(added, Mute{Shown: *found, Until: until})
	}
	mutes = append(without(mutes, added), added...)
	return added, write(mutes)(Path())
}

// Remove unmutes the problems named, by handle or ID.
func Remove(now time.Time, names ...string) error {
	mutes, err := Load(now)
	if err != nil {
		return err
	}
	muted := make([]Shown, len(mutes))
	for i := range mutes {
		muted[i] = mutes[i].Shown
	}
	var removed []Mute
	for _, name := range names {
		found, err := find(muted, name)
		if err != nil {
			return err
		}
		if found == nil {
			return fmt.Errorf("%q is not muted", name)
		}
		removed = append(removed, Mute{Shown: *found})
	}
	return write(without(mutes, removed))(Path())
}

func without(mutes, drop []Mute) []Mute {
	return slices.DeleteFunc(mutes, func(m Mute) bool {
		return slices.ContainsFunc(drop, func(d Mute) bool { return d.ID == m.ID })
	})
}

// find returns nil if no problem has that handle or ID.
func find(among []Shown, name string) (*Shown, error) {
	var found []*Shown
	for i := range among {
		s := &among[i]
		if s.ID == name {
			return s, nil
		}
		if s.Handle() == strings.ToLower(name) {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0], nil
	}
	ids := make([]string, len(found))
	for i, s := range found {
		ids[i] = s.ID
	}
	return nil, fmt.Errorf("%q could be any of these, so give one in full: %s", name, strings.Join(ids, ", "))
}

func read[T any](file string, err error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []T
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return out, nil
}

// write replaces the file whole, since a watch may be reading it.
func write[T any](items []T) func(file string, err error) error {
	return func(file string, err error) error {
		if err != nil {
			return err
		}
		if items == nil {
			items = []T{}
		}
		data, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return err
		}
		dir := filepath.Dir(file)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(dir, filepath.Base(file)+".*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		_, err = tmp.Write(append(data, '\n'))
		if err := errors.Join(err, tmp.Close()); err != nil {
			return err
		}
		return os.Rename(tmp.Name(), file)
	}
}
