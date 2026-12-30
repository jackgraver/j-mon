package query

import "slices"

// HostTarget is where a host was last pulled from: an ssh destination, or
// "local".
type HostTarget struct {
	HostID string
	Target string
}

// Destinations replaces the host ids in names by where those hosts were last
// pulled from. Any other name is taken to be a destination already, as is one
// that is both. Each is returned once, since two pulls from one agent would
// take each other's samples.
func Destinations(known []HostTarget, names []string) []string {
	var out []string
	for _, name := range names {
		isTarget := slices.ContainsFunc(known, func(h HostTarget) bool { return h.Target == name })
		if i := slices.IndexFunc(known, func(h HostTarget) bool { return h.HostID == name }); i >= 0 && !isTarget {
			name = known[i].Target
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
