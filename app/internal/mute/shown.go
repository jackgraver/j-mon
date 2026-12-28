package mute

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/problems"
)

const keepShownFor = 7 * 24 * time.Hour

// SavedProblem is what is kept on disk of a problem that was shown.
type SavedProblem struct {
	ID       string    `json:"id"`
	Host     string    `json:"host"`
	Subject  string    `json:"subject"`
	Detail   string    `json:"detail"`
	Critical bool      `json:"critical"`
	ShownAt  time.Time `json:"shown_at"`
}

// savedProblems are keyed by ID.
type savedProblems map[string]SavedProblem

// SaveShown saves a report's problems for Add to look up. Without that, Add
// would have to pull, and read logs, to learn what a short ID stands for.
func SaveShown(r *problems.Report, now time.Time) error {
	shown := slices.Concat(r.Problems, r.Bursts, r.Muted)
	if len(shown) == 0 {
		return nil
	}
	path, err := recentlyShownPath()
	if err != nil {
		return err
	}
	// Problems from earlier reports are kept, as this one may have checked
	// less: only -logs finds problems in logs.
	saved, err := loadRecentlyShown(now)
	if err != nil {
		// Losing a damaged cache only means showing the problems again.
		saved = savedProblems{}
	}
	for _, p := range shown {
		saved[p.ID] = SavedProblem{
			ID: p.ID, Host: p.Host, Subject: p.Subject, Detail: p.Detail,
			Critical: p.Severity == grade.Crit, ShownAt: now,
		}
	}
	return writeJSON(path, saved)
}

func loadRecentlyShown(now time.Time) (savedProblems, error) {
	path, err := recentlyShownPath()
	if err != nil {
		return nil, err
	}
	saved, err := readJSON[SavedProblem](path)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(saved, func(_ string, p SavedProblem) bool { return now.Sub(p.ShownAt) > keepShownFor })
	return saved, nil
}

func recentlyShownPath() (string, error) {
	dir, err := os.UserCacheDir()
	return filepath.Join(dir, "j-mon", "problems.json"), err
}

// findAll looks problems up by short or full ID. The error for one that isn't
// there is the ID followed by ifMissing.
func (saved savedProblems) findAll(ids []string, ifMissing string) ([]SavedProblem, error) {
	var found []SavedProblem
	for _, id := range ids {
		matches := saved.matching(id)
		switch len(matches) {
		case 0:
			return nil, fmt.Errorf("%q %s", id, ifMissing)
		case 1:
			found = append(found, saved[matches[0]])
		default:
			return nil, fmt.Errorf("%q could be any of these, so give one in full: %s", id, strings.Join(matches, ", "))
		}
	}
	return found, nil
}

// matching returns the full IDs that a short or full one could stand for.
func (saved savedProblems) matching(id string) []string {
	if _, ok := saved[id]; ok {
		return []string{id}
	}
	var matches []string
	for fullID := range saved {
		if problems.ShortID(fullID) == strings.ToLower(id) {
			matches = append(matches, fullID)
		}
	}
	slices.Sort(matches)
	return matches
}
