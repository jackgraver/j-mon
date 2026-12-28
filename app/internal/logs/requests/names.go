package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"j-mon/internal/logs/journal"
)

var errFound = errors.New("found")

// Named returns the services the user means by names. One in known brings its
// aliases; any other must have logged something, or a misspelt name would look
// like a service with nothing to say.
func (h Host) Named(ctx context.Context, known []Service, names []string) ([]Service, error) {
	var services []Service
	for _, name := range names {
		if i := slices.IndexFunc(known, func(s Service) bool { return s.Name == strings.TrimSuffix(name, ".service") }); i >= 0 {
			services = append(services, known[i])
			continue
		}
		if find(known, name) < 0 {
			if err := h.checkLogged(ctx, known, name); err != nil {
				return nil, err
			}
		}
		services = append(services, Service{Name: name})
	}
	return services, nil
}

// checkLogged returns an error listing the names there are if nothing in the
// whole journal is called name.
func (h Host) checkLogged(ctx context.Context, known []Service, name string) error {
	// More than one line, since the agent holds back an unfinished one.
	q := journal.Query{Lines: 20, Sources: []string{name}}
	err := journal.Read(ctx, h.SSH, h.Target, q, func(string) error { return errFound })
	if errors.Is(err, errFound) {
		return nil
	}
	if err != nil {
		return err
	}
	services, err := h.Services(ctx, known)
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return fmt.Errorf("nothing called %q has logged anything", name)
	}
	var have []string
	for _, s := range services {
		have = append(have, s.Name)
	}
	slices.Sort(have)
	return fmt.Errorf("nothing called %q has logged anything; there is %s", name, strings.Join(have, ", "))
}

// SourceNames are all the names that lines of the services can be filed under.
func SourceNames(services []Service) []string {
	var names []string
	for _, s := range services {
		names = append(names, s.names()...)
	}
	return names
}
