package client

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"j-mon/internal/query"
)

// FilesystemHistory returns the thinned history of a host's filesystems from
// the remote collector. One too old to have the endpoint answers ErrNoHost.
func (c *Client) FilesystemHistory(ctx context.Context, hostID string, f query.FilesystemFilter) ([]query.FilesystemSeries, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	var body struct {
		Filesystems []query.FilesystemSeries `json:"filesystems"`
	}
	endpoint := c.endpoint("/hosts/"+url.PathEscape(hostID)+"/filesystems", url.Values{
		"from":   {f.From.Format(time.RFC3339Nano)},
		"to":     {f.To.Format(time.RFC3339Nano)},
		"points": {strconv.Itoa(f.Points)},
	})
	if err := c.get(ctx, endpoint, &body); err != nil {
		return nil, err
	}
	return body.Filesystems, nil
}
