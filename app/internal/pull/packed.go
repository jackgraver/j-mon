package pull

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"

	"j-mon/internal/protocol"
)

// maxResends is how often in a row to ask for the same samples again before
// giving up on the connection.
const maxResends = 3

// packedReader is the collector's end of the packed format on one connection.
type packedReader struct {
	r     *bufio.Reader
	stdin io.Writer
	o     *Options

	backlog string // empty if positions can't be kept for it
	begun   bool
	last    uint64 // cursor of the last frame saved, once begun

	asked   uint64 // how often something has been asked for again
	resends int    // how often of those since the last good frame

	data []byte // buffer for the packed bytes
	prev []byte // the end of the last frame's lines
	text []byte // buffer for prev and the lines unpacked after it
	line []byte
}

// answer replies to the agent's hello with what store holds of its backlog.
func (p *packedReader) answer(ctx context.Context, store Ingester, h *protocol.Hello, res *Result) error {
	var held *protocol.BacklogPosition
	if h.Identifiable() {
		p.backlog = h.Backlog
		var err error
		if held, err = store.BacklogPosition(ctx, h.Backlog); err != nil {
			// Without it the agent only sends more than it has to.
			p.o.Log.WarnContext(ctx, "position in the offsite agent's backlog not known", slog.Any("err", err))
		}
	}
	res.From, res.To = h.First-min(h.First, 1), h.Last
	if held != nil {
		res.From = max(res.From, held.Seq)
	}
	attrs := []slog.Attr{slog.String("backlog", h.Backlog), slog.Uint64("first", h.First), slog.Uint64("last", h.Last)}
	if held != nil {
		attrs = append(attrs, slog.Uint64("held", held.Seq))
	}
	p.o.Log.LogAttrs(ctx, slog.LevelInfo, "offsite agent answered", attrs...)
	if _, err := io.WriteString(p.stdin, protocol.AnswerHello(h, held, p.o.ConnID)); err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	return nil
}

// packedSamples is what a packed frame held.
type packedSamples struct {
	req      *protocol.Request
	first    uint64
	position *protocol.BacklogPosition
	rejected []error
}

// read reads the bytes that follow frame. It returns nil if the frame is to be
// passed over: it was damaged and has been asked for again, or it is one of
// those already on their way when that happened.
func (p *packedReader) read(ctx context.Context, frame *protocol.PullFrame, parse parser) (*packedSamples, error) {
	head := frame.Packed
	if head.Bytes < 0 || head.Bytes > protocol.MaxPackedBytes {
		return nil, fmt.Errorf("the offsite agent announced a frame of %d bytes; at most %d are allowed", head.Bytes, protocol.MaxPackedBytes)
	}
	p.data = slices.Grow(p.data[:0], head.Bytes)[:head.Bytes]
	if _, err := io.ReadFull(p.r, p.data); err != nil {
		return nil, fmt.Errorf("read: connection ended part way through a frame: %w", err)
	}

	bad := errors.New("checksum does not match")
	if head.Intact(frame.Cursor, p.data) {
		// Only a frame that is intact can be known to be an old one. Passing
		// over a damaged one could skip the samples in it for good.
		if head.Resent < p.asked {
			return nil, nil
		}
		if p.begun && head.After > p.last {
			return nil, fmt.Errorf("the offsite agent went from sample %d to %d without sending those between", p.last, head.After)
		}
		p.text = p.text[:0]
		if head.Prev {
			p.text = append(p.text, p.prev...)
		}
		var text []byte
		if text, bad = protocol.UnpackLZ4(p.text, p.data, protocol.MaxUnpackedBytes); bad == nil {
			lines := text[len(p.text):]
			p.text, p.begun, p.resends, p.last = text, true, 0, frame.Cursor
			p.prev = append(p.prev[:0], lines[max(0, len(lines)-protocol.LZ4Reach):]...)
			return p.samples(ctx, frame, lines, parse), nil
		}
	}

	if p.resends == maxResends {
		return nil, fmt.Errorf("samples after %d arrived damaged %d times: %w", p.last, maxResends+1, bad)
	}
	p.resends++
	p.asked++
	p.o.Log.WarnContext(ctx, "samples arrived damaged; asking for them again", slog.Uint64("after", p.last), slog.Any("err", bad))
	if _, err := fmt.Fprintf(p.stdin, "resend %d\n", p.last); err != nil {
		return nil, fmt.Errorf("resend: %w", err)
	}
	return nil, nil
}

func (p *packedReader) samples(ctx context.Context, frame *protocol.PullFrame, text []byte, parse parser) *packedSamples {
	out := &packedSamples{req: &protocol.Request{}}
	for len(text) > 0 {
		line, rest, ok := protocol.CutBacklogLine(text)
		text = rest
		if !ok {
			out.rejected = append(out.rejected, errors.New("a line in the offsite agent's backlog is not a sample"))
			continue
		}
		if out.first == 0 {
			out.first = line.Seq
		}
		if line.Seq == frame.Cursor && frame.Cursor > frame.Packed.After && p.backlog != "" {
			out.position = &protocol.BacklogPosition{Backlog: p.backlog, Seq: line.Seq, AtMs: line.AtMs}
		}
		// One at a time, so that a bad one costs only itself.
		p.line = append(p.line[:0], `{"metrics":{"resourceMetrics":[`...)
		p.line = append(p.line, line.JSON...)
		p.line = append(p.line, `]}}`...)
		_, req, err := parse(ctx, p.line)
		if err != nil {
			out.rejected = append(out.rejected, err)
			continue
		}
		out.req.ResourceMetrics = append(out.req.ResourceMetrics, req.GetResourceMetrics()...)
	}
	return out
}
