package pull

import (
	"context"
	"crypto/rand"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"j-mon/internal/protocol"
)

// NewConnID returns a random id for one connection to an agent. 40 bits keep
// ids distinct over a whole history while staying short enough to type.
func NewConnID() string { return strings.ToLower(rand.Text()[:8]) }

// Meter measures a pull from around the receive loop. It can be read while
// the pull runs. A nil Meter measures nothing.
type Meter struct {
	received atomic.Uint64
	waiting  atomic.Int64
	since    atomic.Int64 // Unix nanoseconds, or 0
	saving   atomic.Int64
	version  atomic.Value // string
}

// Received is how many bytes the agent's output came to, before unpacking it.
// ssh has already undone its own compression by then, so fewer crossed the
// network.
func (m *Meter) Received() uint64 { return m.received.Load() }

// Waiting is the time spent waiting for the agent's output, including for the
// connection to open. A wait counts once it is over.
func (m *Meter) Waiting() time.Duration { return time.Duration(m.waiting.Load()) }

// WaitingSince is when the current wait began, or zero outside of one.
func (m *Meter) WaitingSince() time.Time {
	if ns := m.since.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// Saving is the time spent writing samples to the database.
func (m *Meter) Saving() time.Duration { return time.Duration(m.saving.Load()) }

// AgentVersion is empty until a sample has been saved.
func (m *Meter) AgentVersion() string {
	v, _ := m.version.Load().(string)
	return v
}

func (m *Meter) reader(r io.Reader) io.Reader {
	if m == nil {
		return r
	}
	return &meteredReader{r, m}
}

func (m *Meter) ingester(store Ingester) Ingester {
	if m == nil {
		return store
	}
	return &meteredIngester{store, m}
}

type meteredReader struct {
	r io.Reader
	m *Meter
}

func (r *meteredReader) Read(p []byte) (int, error) {
	start := time.Now()
	r.m.since.Store(start.UnixNano())
	n, err := r.r.Read(p)
	r.m.since.Store(0)
	r.m.waiting.Add(int64(time.Since(start)))
	r.m.received.Add(uint64(n))
	return n, err
}

type meteredIngester struct {
	Ingester
	m *Meter
}

func (i *meteredIngester) SaveReport(ctx context.Context, r *protocol.Report, receivedAt time.Time) (protocol.Response, error) {
	if r.Host.AgentVersion != "" {
		i.m.version.Store(r.Host.AgentVersion)
	}
	start := time.Now()
	defer func() { i.m.saving.Add(int64(time.Since(start))) }()
	return i.Ingester.SaveReport(ctx, r, receivedAt)
}
