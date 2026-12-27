package query

import (
	"context"
	"slices"
)

// HideServices is src without the services named, which are left out of
// every host's current list and history alike. Nothing is deleted, and a
// collector serves them to other readers as before.
func HideServices(src Source, names []string) Source {
	if len(names) == 0 {
		return src
	}
	return &hiding{src, names}
}

type hiding struct {
	Source
	names []string
}

func (h *hiding) hides(name string) bool { return slices.Contains(h.names, name) }

func (h *hiding) Overview(ctx context.Context, history int) ([]HostStatus, error) {
	hosts, err := h.Source.Overview(ctx, history)
	for i := range hosts {
		h.trim(hosts[i].Services)
	}
	return hosts, err
}

func (h *hiding) Host(ctx context.Context, id string, history int) (*HostStatus, error) {
	host, err := h.Source.Host(ctx, id, history)
	if host != nil {
		h.trim(host.Services)
	}
	return host, err
}

func (h *hiding) ServiceHistory(ctx context.Context, hostID string, f ServiceFilter) ([]ServiceSeries, error) {
	series, err := h.Source.ServiceHistory(ctx, hostID, f)
	return slices.DeleteFunc(series, func(s ServiceSeries) bool { return h.hides(s.Name) }), err
}

func (h *hiding) trim(list *ServiceList) {
	if list == nil {
		return
	}
	hidden := func(s Service) bool {
		if !h.hides(s.Name) {
			return false
		}
		if !slices.Contains(list.Hidden, s.Name) {
			list.Hidden = append(list.Hidden, s.Name)
		}
		return true
	}
	list.Services = slices.DeleteFunc(list.Services, hidden)
	list.Gone = slices.DeleteFunc(list.Gone, hidden)
	slices.Sort(list.Hidden)
}
