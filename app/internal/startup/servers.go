package startup

import (
	"context"
	"slices"
	"strings"

	"j-mon/internal/query"
	"j-mon/internal/storage"
)

// pulledServers is where each of hosts was last pulled from, without those
// that never were.
func pulledServers(hosts []query.HostStatus) []query.HostTarget {
	var out []query.HostTarget
	for i := range hosts {
		if h := &hosts[i]; h.PulledFrom != "" {
			out = append(out, query.HostTarget{HostID: h.Host.ID, Target: h.PulledFrom})
		}
	}
	return out
}

// serverID is the id of the server called name, which may also be the ssh
// destination it was last pulled from. An unknown name is returned as it is.
func serverID(ctx context.Context, src query.Source, name string) (string, error) {
	hosts, err := src.Overview(ctx, 1)
	if err != nil {
		return "", err
	}
	id := name
	for i := range hosts {
		if hosts[i].Host.ID == name {
			return name, nil
		}
		if hosts[i].PulledFrom == name {
			id = hosts[i].Host.ID
		}
	}
	return id, nil
}

// destinationsIn is query.Destinations with the servers the database at dbPath
// knows.
func destinationsIn(ctx context.Context, dbPath string, names []string) ([]string, error) {
	store, err := storage.Open(dbPath)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	known, err := store.HostTargets(ctx)
	if err != nil {
		return nil, err
	}
	return query.Destinations(known, names), nil
}

// knownServersHint lists the known servers if one of targets isn't among them,
// so may be a misspelling of one.
func knownServersHint(known []query.HostTarget, targets []string) string {
	isKnown := func(target string) bool {
		return slices.ContainsFunc(known, func(h query.HostTarget) bool { return h.Target == target })
	}
	if len(known) == 0 || !slices.ContainsFunc(targets, func(t string) bool { return !isKnown(t) }) {
		return ""
	}
	names := make([]string, len(known))
	for i, h := range known {
		names[i] = h.HostID
		if h.Target != h.HostID {
			names[i] += " (" + h.Target + ")"
		}
	}
	return "servers pulled before: " + strings.Join(names, ", ")
}
