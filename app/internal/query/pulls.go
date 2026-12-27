package query

import "time"

// Pull is one connection to an offsite agent: an on-demand pull, or a live
// connection from when it opened to when it dropped.
type Pull struct {
	// ID is also on the collector's log lines about this connection.
	ID string `json:"id"`

	// Target is the ssh destination, or "local".
	Target string `json:"target"`

	// HostID is the host that answered; empty if it sent no samples.
	HostID string `json:"host_id,omitempty"`

	Live bool `json:"live"`

	Started time.Time `json:"started"`

	// Updated is when this was last written, which happens every so often
	// while the connection is open.
	Updated time.Time `json:"updated"`

	// CaughtUp is when the whole backlog had been saved.
	CaughtUp *time.Time `json:"caught_up,omitempty"`

	// Ended is nil while the connection is open, and stays nil if the
	// collector died before it could say how it went.
	Ended  *time.Time `json:"ended,omitempty"`
	Result PullResult `json:"result,omitempty"`

	Accepted  int `json:"accepted"`
	Duplicate int `json:"duplicate"`
	Rejected  int `json:"rejected"`

	// ReceivedBytes is the size of what the agent sent as the collector read
	// it: compressed, unless the agent sent the plain format. ssh compresses it
	// again, so a little less than this crossed the network.
	ReceivedBytes uint64 `json:"received_bytes"`

	// WaitMs is the time spent waiting for the agent's data, and SaveMs
	// writing it to the database. The rest went on decoding.
	WaitMs int64 `json:"wait_ms"`
	SaveMs int64 `json:"save_ms"`

	// Error is why it failed, or if it didn't, why the first rejected sample
	// was.
	Error string `json:"error,omitempty"`

	AgentVersion string `json:"agent_version,omitempty"`
}

// PullResult is how a connection ended; empty if it hasn't.
type PullResult string

const (
	// PullOK is an on-demand pull that saved the whole backlog, or a live
	// connection that did and was then stopped from this end.
	PullOK PullResult = "ok"
	// PullFailed includes a live connection that dropped, however long after.
	PullFailed PullResult = "failed"
	// PullInterrupted was stopped from this end before the backlog was saved.
	PullInterrupted PullResult = "interrupted"
)

// PullLostAfter is several times the interval at which an open connection's
// record is refreshed.
const PullLostAfter = 3 * time.Minute

// Lost reports a pull whose collector stopped without recording how it ended.
func (p *Pull) Lost(now time.Time) bool {
	return p.Ended == nil && now.Sub(p.Updated) > PullLostAfter
}

// Took is how long the connection has lasted, as far as is known.
func (p *Pull) Took(now time.Time) time.Duration {
	switch {
	case p.Ended != nil:
		return p.Ended.Sub(p.Started)
	case p.Lost(now):
		return p.Updated.Sub(p.Started)
	}
	return now.Sub(p.Started)
}

// MaxPulls caps how much history one read returns.
const MaxPulls = 1000

// PullFilter selects from the history of pulls.
type PullFilter struct {
	// Server is a target or a host id; empty means every server.
	Server string

	// Limit is from 1 to MaxPulls.
	Limit int
}
