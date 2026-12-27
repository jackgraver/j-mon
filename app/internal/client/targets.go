package client

import (
	"context"
	"errors"

	"j-mon/internal/query"
)

// Targets returns how the remote collector's own pulling is going. One too
// old to have the endpoint reports none, which already means unknown.
func (c *Client) Targets(ctx context.Context) ([]query.TargetStatus, error) {
	var body struct {
		Targets []query.TargetStatus `json:"targets"`
	}
	err := c.get(ctx, c.endpoint("/targets", nil), &body)
	if errors.Is(err, query.ErrNoHost) { // what get makes of any 404
		return nil, nil
	}
	return body.Targets, err
}
