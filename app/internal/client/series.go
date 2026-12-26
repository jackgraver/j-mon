package client

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// MetricSources lists what has sent app metrics to the remote collector.
func (c *Client) MetricSources(ctx context.Context) ([]query.MetricSource, error) {
	var body struct {
		Sources []query.MetricSource `json:"sources"`
	}
	if err := c.getSeries(ctx, "/sources", nil, &body); err != nil {
		return nil, err
	}
	return body.Sources, nil
}

// Series reads one metric over a window from the remote collector.
func (c *Client) Series(ctx context.Context, q query.SeriesQuery) ([]query.Series, error) {
	var body struct {
		Series []query.Series `json:"series"`
	}
	params := url.Values{"metric": {q.Metric}, "since": {strconv.FormatInt(q.Since.UnixMilli(), 10)}}
	if q.Source != "" {
		params.Set("source", q.Source)
	}
	if err := c.getSeries(ctx, "/series", params, &body); err != nil {
		return nil, err
	}
	return body.Series, nil
}

func (c *Client) getSeries(ctx context.Context, path string, params url.Values, into any) error {
	u := *c.base
	u.Path = c.base.Path + "/" + protocol.Version + path
	u.RawQuery = params.Encode()
	err := c.get(ctx, u.String(), into)
	if errors.Is(err, query.ErrNoHost) {
		// These endpoints answer an unknown name with an empty list, so a
		// 404 means the path itself is unknown.
		return errors.New("the remote collector is too old to have app metrics; update j-mon there")
	}
	return err
}
