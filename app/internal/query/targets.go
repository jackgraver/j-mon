package query

import "time"

// TargetStatus is how an always-on collector's own pulling of one agent is
// going, as opposed to what the agent reports. It is what tells a host that
// has gone quiet from one the collector has not been able to ask.
//
// Only `serve` records these. A database filled by one-shot pulls has none,
// which means unknown and not healthy.
type TargetStatus struct {
	// Target is the ssh destination, or "local".
	Target string `json:"target"`

	// HostID is the host that last answered there; empty if none ever has.
	HostID string `json:"host_id,omitempty"`

	// LastAttempt is when the newest session was started.
	LastAttempt *time.Time `json:"last_attempt,omitempty"`

	// LastSuccess is when the collector last held everything the agent had.
	// It keeps moving while a session is open, whether or not the agent has
	// anything new to send.
	LastSuccess *time.Time `json:"last_success,omitempty"`

	// LastError is kept after a recovery; Failures counts the failed
	// sessions since the last success, so it says whether the error is current.
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	Failures    int        `json:"failures"`

	// GapFrom and GapUntil bound the newest run of samples the agent had
	// already deleted when this collector came for them, which usually means
	// a second collector acked them.
	GapFrom  *time.Time `json:"gap_from,omitempty"`
	GapUntil *time.Time `json:"gap_until,omitempty"`
}

// TargetState is a TargetStatus reduced to what to do about it.
type TargetState string

const (
	// TargetPending is connecting, or catching up after a restart.
	TargetPending TargetState = "pending"
	// TargetLive is being pulled: if its host is stale, the host is silent.
	TargetLive TargetState = "live"
	// TargetFailing has failed since it last succeeded.
	TargetFailing TargetState = "failing"
	// TargetStopped has no recent success and no failure to explain it: the
	// collector is down, or still working through a long backlog.
	TargetStopped TargetState = "stopped"
)

// TargetStoppedAfter is several times the interval at which a collector
// refreshes LastSuccess on an open session.
const TargetStoppedAfter = 3 * time.Minute

// State grades the target as of now.
func (t *TargetStatus) State(now time.Time) TargetState {
	switch {
	case t.Failures > 0:
		return TargetFailing
	case t.LastSuccess != nil && now.Sub(*t.LastSuccess) <= TargetStoppedAfter:
		return TargetLive
	case t.LastAttempt == nil || now.Sub(*t.LastAttempt) <= TargetStoppedAfter:
		return TargetPending
	}
	return TargetStopped
}

// GapShownFor is how long a detected gap is worth reporting. The history
// stays incomplete, but by then either someone has dealt with it or knows.
const GapShownFor = 24 * time.Hour

// RecentGap reports whether samples went missing within GapShownFor.
func (t *TargetStatus) RecentGap(now time.Time) bool {
	return t.GapFrom != nil && t.GapUntil != nil && now.Sub(*t.GapUntil) < GapShownFor
}
