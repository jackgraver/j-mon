package client

import (
	"context"
	"net/url"
	"time"

	"j-mon/internal/query"
)

// AgentChanges reads them from the remote collector. One too old to have the
// endpoint answers ErrNoHost.
func (c *Client) AgentChanges(ctx context.Context, hostID string, receivedSince time.Time) ([]query.AgentReading, error) {
	var body struct {
		Changes []query.AgentReading `json:"changes"`
	}
	endpoint := c.endpoint("/hosts/"+url.PathEscape(hostID)+"/agent", url.Values{"since": {receivedSince.Format(time.RFC3339Nano)}})
	if err := c.get(ctx, endpoint, &body); err != nil {
		return nil, err
	}
	return body.Changes, nil
}
