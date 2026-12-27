package protocol

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"strconv"
)

// PackedFormat is the newest packed format this end reads. The format, and
// the exchange of hellos before it, are described in the agent's packed.rs.
const PackedFormat = 1

const (
	// MaxUnpackedBytes bounds what one packed frame may unpack to. The agent
	// sends files that come to more in pieces.
	MaxUnpackedBytes = 16 << 20

	// MaxPackedBytes is what incompressible data of that size packs to.
	MaxPackedBytes = MaxUnpackedBytes + MaxUnpackedBytes/255 + 64

	maxBacklogID = 64
)

// Hello is the first thing an agent sends when asked for the packed format.
type Hello struct {
	Format int `json:"format"`

	// Backlog identifies the agent's backlog. Sequence numbers from two
	// different ones have nothing to do with each other.
	Backlog string `json:"backlog"`

	// First and Last are the range of sequence numbers in it.
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
}

// Packed describes the bytes that follow a frame with one.
type Packed struct {
	// After is the cursor of the frame before, so nothing between it and this
	// frame's cursor is missing.
	After uint64 `json:"after"`
	Bytes int    `json:"bytes"`
	CRC32 uint32 `json:"crc32"`

	// Prev means that the block refers to the lines of the frame before.
	Prev bool `json:"prev"`

	// Resent is how many times the agent had been asked to send something again
	// when it sent this.
	Resent uint64 `json:"resent"`
}

// BacklogPosition is the last sample saved from an agent's backlog.
type BacklogPosition struct {
	Backlog string
	Seq     uint64
	// AtMs tells the sample from another that got the same number, in a
	// backlog restored from an older copy.
	AtMs uint64
}

// AnswerHello is the line to answer h with. held is nil if nothing is known
// to be saved from that backlog.
func AnswerHello(h *Hello, held *BacklogPosition, connID string) string {
	line := fmt.Sprintf("hello format=%d", max(0, min(h.Format, PackedFormat)))
	if held != nil {
		line += fmt.Sprintf(" held=%d@%d", held.Seq, held.AtMs)
	}
	if connID != "" {
		line += " conn=" + connID
	}
	return line + "\n"
}

// Identifiable reports whether positions can be kept for this backlog.
func (h *Hello) Identifiable() bool { return h.Backlog != "" && len(h.Backlog) <= maxBacklogID }

// Intact reports whether data is what the agent sent after a frame with this
// cursor. If not, the numbers in the frame are as doubtful as the data.
func (p *Packed) Intact(cursor uint64, data []byte) bool {
	head := binary.LittleEndian.AppendUint64(nil, p.After)
	head = binary.LittleEndian.AppendUint64(head, cursor)
	head = binary.LittleEndian.AppendUint64(head, p.Resent)
	return crc32.Update(crc32.ChecksumIEEE(head), crc32.IEEETable, data) == p.CRC32
}

// BacklogLine is one sample as the agent stores it.
type BacklogLine struct {
	Seq  uint64
	AtMs uint64
	// JSON is a list of OTLP ResourceMetrics without its brackets.
	JSON []byte
}

// CutBacklogLine splits the first line off text. ok is false if it isn't a
// sample's.
func CutBacklogLine(text []byte) (line BacklogLine, rest []byte, ok bool) {
	raw, rest, whole := bytes.Cut(text, []byte("\n"))
	seq, raw, hasTime := bytes.Cut(raw, []byte("\t"))
	at, json, hasJSON := bytes.Cut(raw, []byte("\t"))
	if !whole || !hasTime || !hasJSON {
		return line, rest, false
	}
	var seqErr, atErr error
	line.Seq, seqErr = strconv.ParseUint(string(seq), 10, 64)
	line.AtMs, atErr = strconv.ParseUint(string(at), 10, 64)
	line.JSON = json
	return line, rest, seqErr == nil && atErr == nil
}
