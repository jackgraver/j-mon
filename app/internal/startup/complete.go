package startup

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/config"
	"j-mon/internal/query"
)

// The lookups behind Tab completion. They read the database on this computer
// even if J_MON_REMOTE names another: a Tab shouldn't wait for the network.

func completeServer(_ *jcli.Call, w jcli.Word) ([]string, error) {
	switch w.Flag {
	case "", "pull", "ssh":
		return serverNames(w)
	}
	return nil, nil
}

func completeExplore(c *jcli.Call, w jcli.Word) ([]string, error) {
	if w.Flag == "" && len(c.Args) == 1 {
		return serviceNames(w, c.Args[0])
	}
	return completeServer(c, w)
}

func completeLogs(c *jcli.Call, w jcli.Word) ([]string, error) {
	switch server := w.Given("ssh"); {
	case w.Flag == "level":
		return []string{"debug", "info", "warn", "error"}, nil
	case w.Flag == "source", w.Flag == "" && c.Command == "routes" && server != "":
		return serviceNames(w, server)
	case w.Flag == "ssh":
		return serverNames(w)
	}
	return nil, nil
}

func completeApp(_ *jcli.Call, w jcli.Word) ([]string, error) {
	if w.Flag != "" && w.Flag != "app" {
		return nil, nil
	}
	return fromSources(w, func(s *query.MetricSource) []string { return []string{s.Label()} })
}

func completeMetric(c *jcli.Call, w jcli.Word) ([]string, error) {
	if w.Flag != "" {
		return completeApp(c, w)
	}
	app := w.Given("app")
	return fromSources(w, func(s *query.MetricSource) []string {
		if app != "" && s.Label() != app {
			return nil
		}
		names := make([]string, len(s.Metrics))
		for i, m := range s.Metrics {
			names[i] = m.Name
		}
		return names
	})
}

func completeHide(_ *jcli.Call, w jcli.Word) ([]string, error) { return serviceNames(w, "") }

func completeUnhide(*jcli.Call, jcli.Word) ([]string, error) { return config.LoadHide() }

// serverNames is the id of every server, or their ssh destinations if that is
// what is being typed. Offering both at once would list each server twice.
func serverNames(w jcli.Word) ([]string, error) {
	hosts, err := localHosts(w)
	if err != nil {
		return nil, err
	}
	var ids, targets []string
	for i := range hosts {
		ids = append(ids, hosts[i].Host.ID)
		targets = append(targets, hosts[i].PulledFrom)
	}
	if slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, w.Typed) }) {
		return ids, nil
	}
	return targets, nil
}

// serviceNames is what runs on server, given by id or ssh destination, or on
// any if it is empty.
func serviceNames(w jcli.Word, server string) ([]string, error) {
	hosts, err := localHosts(w)
	if err != nil {
		return nil, err
	}
	var names []string
	for i := range hosts {
		h := &hosts[i]
		if server != "" && server != h.Host.ID && server != h.PulledFrom {
			continue
		}
		for _, s := range cli.ServicesOf(h) {
			names = append(names, s.Name)
		}
	}
	return unique(names), nil
}

func localHosts(w jcli.Word) (hosts []query.HostStatus, err error) {
	err = withLocalSource(w, func(ctx context.Context, src query.Source) error {
		hosts, err = src.Overview(ctx, 1)
		return err
	})
	return hosts, err
}

func fromSources(w jcli.Word, names func(*query.MetricSource) []string) (out []string, err error) {
	err = withLocalSource(w, func(ctx context.Context, src query.Source) error {
		sources, err := src.MetricSources(ctx)
		for i := range sources {
			out = append(out, names(&sources[i])...)
		}
		return err
	})
	return unique(out), err
}

func withLocalSource(w jcli.Word, read func(context.Context, query.Source) error) error {
	ctx := context.Background()
	// hide has no -db flag to declare the variable on.
	db := dbOpts{DBPath: cmp.Or(w.Given("db"), os.Getenv("J_MON_DB"), config.DefaultDBPath())}
	src, _, closeSrc, err := openSource(ctx, &displayOpts{dbOpts: db})
	if err != nil {
		return err
	}
	defer closeSrc()
	return read(ctx, src)
}

func unique(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}
