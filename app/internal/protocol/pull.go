package protocol

import "encoding/json"

// # Pull transport
//
// The collector does not have to run all the time. Agents spool every sample
// to their own disk, and the collector fetches the backlog whenever it does
// run, by executing the agent over SSH:
//
//	ssh <host> j-mon-agent export [--follow] --packed
//
// Pull rather than push because the collector is the end that comes and
// goes: typically on your computer, behind NAT, which a server cannot reach
// but which can always reach the server. SSH because it is already there —
// the operator's existing login is the authentication, no port is opened on either end,
// and the agent needs no network code at all.
//
// Each data frame carries an OTLP metrics request in OTLP/JSON, the same
// thing a POST to MetricsPath does, and goes through the same decoding,
// validation and storage.
//
// # The stream
//
// The agent writes one JSON PullFrame per line to stdout. The collector
// writes lines of the form
//
//	ack <cursor>
//
// to the agent's stdin once everything up to that cursor is stored, and the
// agent deletes the spooled samples the ack covers, while it goes on sending.
// Nothing is deleted on read, so after a transfer cut off midway whatever was
// not acked is sent again next time; the (host, timestamp) idempotency rule
// turns the repeats into duplicates.
//
// After the backlog the agent sends a frame with CaughtUp set. A one-shot
// pull acks and closes stdin there, which ends the session. A follow keeps
// reading frames as the agent samples, acking as it goes, until it closes
// stdin itself.
//
// # The packed format
//
// The above is the plain format, which is about twenty times larger than it
// has to be: the agent's finished files are compressed, and it unpacks them to
// send it. With --packed it sends them as they are. An agent that knows the
// flag begins with a frame that has a Hello, which AnswerHello answers, and its
// data frames then have Packed instead of Metrics, each followed by that many
// bytes. An older agent ignores the flag, and so does a key in authorized_keys
// with a fixed command, so the plain format has to be expected regardless.

// PullFrame is one line of `j-mon-agent export` output.
type PullFrame struct {
	// Metrics is present on data frames: an OTLP ExportMetricsServiceRequest
	// in OTLP/JSON, for ParseRequest. ParseAgentFrame leaves it empty.
	Metrics json.RawMessage `json:"metrics,omitempty"`

	// Cursor is the agent's spool position for the newest sample in
	// Metrics: the value to ack once it is stored. It is a sequence
	// number, not a timestamp, so a clock stepped backwards cannot make an
	// ack cover samples the collector never received.
	Cursor uint64 `json:"cursor,omitempty"`

	// CaughtUp marks the end of the backlog.
	CaughtUp bool `json:"caught_up,omitempty"`

	// The rest is only in the packed format.

	Hello *Hello `json:"hello,omitempty"`

	Packed *Packed `json:"packed,omitempty"`

	// Damaged names a file the agent could not read. It has set the file
	// aside, and the samples in it will not come.
	Damaged string `json:"damaged,omitempty"`
}
