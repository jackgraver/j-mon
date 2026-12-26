// Package explore is the interactive way from a metric to the logs behind
// it: pick a host and a service, put the cursor on a spike, and open that
// service's logs from that moment.
//
// The model reads metrics through query.Source, so it works on the local
// database and on a remote collector alike. Logs always come over ssh from
// the machine this runs on; see resolveTarget.
package explore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"j-mon/internal/logs"
	"j-mon/internal/logs/tui"
	"j-mon/internal/pull"
	"j-mon/internal/query"
)

// Options configure a session.
type Options struct {
	Source query.Source
	// Remote is whether Source is a collector on another machine.
	Remote bool
	// Host and Service are where to start; empty lets the user pick.
	Host, Service string
	// SSH overrides where each host's logs are read, by host id. The entry
	// for "" is for every host without one of its own.
	SSH map[string]string
}

// Run shows the explorer until the user quits.
func Run(ctx context.Context, o Options) error {
	if o.Host != "" {
		if _, err := o.Source.Host(ctx, o.Host, 1); errors.Is(err, query.ErrNoHost) {
			return fmt.Errorf("no host %q is known to this collector", o.Host)
		} else if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := newModel(ctx, o)
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	if m.logs != nil {
		m.logs.Close()
	}
	return err
}

// ParseSSH reads the -ssh flag: ssh destinations separated by commas or
// spaces, each for one host ("web-01=jack@web") or, alone, for all of them.
func ParseSSH(items []string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range items {
		host, dest, named := strings.Cut(item, "=")
		if !named {
			host, dest = "", item
		}
		if dest == "" || strings.HasPrefix(item, "-") || strings.HasPrefix(dest, "-") || named && host == "" {
			return nil, fmt.Errorf("-ssh %q: want an ssh destination, or host=destination", item)
		}
		if _, dup := out[host]; dup {
			return nil, fmt.Errorf("-ssh %q: more than one destination for the same host", item)
		}
		out[host] = dest
	}
	return out, nil
}

// resolveTarget says where to run j-mon-agent for a host's logs: what the
// user said, or else where the collector pulled the host's metrics from.
func (o *Options) resolveTarget(h *query.HostStatus) (string, error) {
	id := h.Host.ID
	for _, key := range []string{id, ""} {
		if dest, ok := o.SSH[key]; ok {
			return dest, nil
		}
	}
	hint := fmt.Sprintf("pass -ssh %s=user@host (or set J_MON_SSH)", id)
	switch {
	case h.PulledFrom == "":
		return "", fmt.Errorf("where to read %s's logs is not known, since it has not been pulled over ssh: %s", id, hint)
	case h.PulledFrom == pull.Local && o.Remote:
		return "", fmt.Errorf("%s is the collector's own machine, so its ssh destination is not known here: %s", id, hint)
	}
	return h.PulledFrom, nil
}

// openLogs starts reading a service's lines. A field of the model so that
// tests need no ssh.
type openLogs func(logs.Excerpt) (tui.Feed, error)

func readExcerpt(ctx context.Context) openLogs {
	return func(e logs.Excerpt) (tui.Feed, error) { return e.Start(ctx) }
}
