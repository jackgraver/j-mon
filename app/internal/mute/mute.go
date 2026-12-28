// Package mute keeps problems the user already knows of out of
// `j-mon problems` for a while.
package mute

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/problems"
)

// Mute holds the problem as it was when it was muted.
type Mute struct {
	SavedProblem
	// Until is zero for a mute that never ends.
	Until time.Time `json:"until,omitzero"`
}

func (m Mute) ended(now time.Time) bool { return !m.Until.IsZero() && !now.Before(m.Until) }

// silences is false for a problem that has turned critical since it was muted.
func (m Mute) silences(p problems.Problem) bool {
	turnedCritical := p.Severity == grade.Crit && !m.Critical
	return !turnedCritical
}

// Mutes are keyed by problem ID.
type Mutes map[string]Mute

// Load returns the mutes that have not ended.
func Load(now time.Time) (Mutes, error) {
	path, err := mutesPath()
	if err != nil {
		return nil, err
	}
	mutes, err := readJSON[Mute](path)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(mutes, func(_ string, m Mute) bool { return m.ended(now) })
	return mutes, nil
}

func (mutes Mutes) save() error {
	path, err := mutesPath()
	if err != nil {
		return err
	}
	return writeJSON(path, mutes)
}

func mutesPath() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "j-mon", "mutes.json"), err
}

// Filter moves the muted problems and bursts of a report to Muted.
func (mutes Mutes) Filter(r *problems.Report) {
	for _, list := range []*[]problems.Problem{&r.Problems, &r.Bursts} {
		var unmuted []problems.Problem
		for _, p := range *list {
			if m, ok := mutes[p.ID]; ok && m.silences(p) {
				r.Muted = append(r.Muted, p)
			} else {
				unmuted = append(unmuted, p)
			}
		}
		*list = unmuted
	}
}

// SoonestToEnd lists the mutes in the order they end.
func (mutes Mutes) SoonestToEnd() []Mute {
	return slices.SortedFunc(maps.Values(mutes), func(a, b Mute) int {
		aForever, bForever := a.Until.IsZero(), b.Until.IsZero()
		switch {
		case aForever && !bForever:
			return 1
		case bForever && !aForever:
			return -1
		}
		return cmp.Or(a.Until.Compare(b.Until), cmp.Compare(a.ID, b.ID))
	})
}

// Add mutes problems, given by short or full ID, and returns their mutes. A
// zero until mutes them forever. Any that were already muted get a new mute.
func Add(now, until time.Time, ids ...string) (Mutes, error) {
	mutes, err := Load(now)
	if err != nil {
		return nil, err
	}
	mutable, err := loadRecentlyShown(now)
	if err != nil {
		return nil, err
	}
	for id, m := range mutes {
		if _, ok := mutable[id]; !ok {
			mutable[id] = m.SavedProblem
		}
	}
	found, err := mutable.findAll(ids, `is not the ID of a problem shown lately; "j-mon problems" lists them`)
	if err != nil {
		return nil, err
	}
	added := Mutes{}
	for _, p := range found {
		added[p.ID] = Mute{SavedProblem: p, Until: until}
	}
	maps.Copy(mutes, added)
	return added, mutes.save()
}

// Remove unmutes problems, given by short or full ID.
func Remove(now time.Time, ids ...string) error {
	mutes, err := Load(now)
	if err != nil {
		return err
	}
	muted := savedProblems{}
	for id, m := range mutes {
		muted[id] = m.SavedProblem
	}
	found, err := muted.findAll(ids, "is not muted")
	if err != nil {
		return err
	}
	for _, p := range found {
		delete(mutes, p.ID)
	}
	return mutes.save()
}
