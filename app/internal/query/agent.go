package query

import (
	"time"

	"j-mon/internal/protocol"
)

// AgentReading is what an agent had lost, thinned, dropped and found damaged so
// far, at one sample.
type AgentReading struct {
	At time.Time `json:"at"`
	protocol.AgentCounts
}
