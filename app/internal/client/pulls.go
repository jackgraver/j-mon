package client

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"j-mon/internal/query"
)

func (c *Client) Pulls(ctx context.Context, f query.PullFilter) ([]query.Pull, error) {
	q := url.Values{"limit": {strconv.Itoa(f.Limit)}}
	if f.Server != "" {
		q.Set("server", f.Server)
	}
	var body struct {
		Pulls []query.Pull `json:"pulls"`
	}
	err := c.get(ctx, c.endpoint("/pulls", q), &body)
	if errors.Is(err, query.ErrNoHost) { // what get makes of any 404
		return nil, errors.New("the collector is too old to keep a history of pulls")
	}
	return body.Pulls, err
}
