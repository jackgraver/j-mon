// Package pull fetches spooled samples from an agent over SSH and stores
// them. It is the collector's half of the pull transport described in
// package protocol: run `j-mon-agent export` on the host, store each report it
// streams, and ack each one so the agent can free its spool.
//
// The ordering is the whole safety argument. A report is acked only after it
// is committed, so a crash, a dropped connection or a storage error at any
// point leaves the agent holding everything not yet stored, and the next
// pull sends it again. Repeats are harmless: they are counted as duplicates.
package pull

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"j-mon/internal/protocol"
)

// DefaultAgentCommand is what runs on the far end of the SSH session.
const DefaultAgentCommand = "j-mon-agent export"

// Local is a target that runs the agent command on this machine rather than
// over SSH, for a collector on the same box as its agent.
const Local = "local"

// maxFrameBytes bounds one line of agent output. The agent sends at most a
// few hundred samples per frame, comfortably under this.
const maxFrameBytes = 64 << 20

// DefaultSSH is the ssh invocation the target and agent command are
// appended to. BatchMode makes a missing key fail rather than prompt into a
// terminal the user cannot see; -C takes 17% off the packed format, and more off
// the plain one.
var DefaultSSH = []string{
	"ssh",
	"-o", "BatchMode=yes",
	"-o", "ConnectTimeout=10",
	"-o", "ServerAliveInterval=15",
	"-o", "ServerAliveCountMax=3",
	"-C",
}

// Ingester stores a report; storage.Store satisfies it.
type Ingester interface {
	SaveReport(ctx context.Context, r *protocol.Report, receivedAt time.Time) (protocol.Response, error)

	SaveHostTarget(ctx context.Context, hostID, target string, at time.Time) error

	// BacklogPosition is nil if nothing from that backlog has been saved.
	BacklogPosition(ctx context.Context, backlog string) (*protocol.BacklogPosition, error)

	// SaveBacklogPosition is for when there is no report to save it with.
	SaveBacklogPosition(ctx context.Context, p *protocol.BacklogPosition, at time.Time) error
}

// Options configures one pull.
type Options struct {
	// Target is an ssh destination (user@host, or a Host alias from
	// ~/.ssh/config), or Local.
	Target string

	// AgentCommand defaults to DefaultAgentCommand.
	AgentCommand string

	// SSH defaults to DefaultSSH.
	SSH []string

	// Follow keeps the session open after the backlog, storing each new
	// sample as the agent takes it, until ctx is cancelled.
	Follow bool

	// Stall ends a pull without Follow once the agent has sent nothing for this
	// long. Defaults to DefaultStall. ssh notices a dead connection, but not a hung
	// remote command.
	Stall time.Duration

	// MaxClockSkew is how far into the future a sample may be stamped.
	// Defaults to 24h, matching the HTTP ingest.
	MaxClockSkew time.Duration

	// Now is overridable for tests.
	Now func() time.Time

	// Log receives per-report detail. Defaults to discarding it.
	Log *slog.Logger

	// OnProgress, if set, is called with the running totals once the agent has
	// said what it has, and after each stored report. A follow uses it to know when to redraw.
	OnProgress func(Result)

	// OnFirst, if set, is called before the session's first report is stored,
	// with the time and spool sequence number of the oldest sample in it. The
	// number assumes nothing is missing within a plain frame, so it is then too
	// high if the agent has thinned its backlog.
	OnFirst func(hostID string, at time.Time, seq uint64)

	// ConnID identifies this connection in the pull history and the logs.
	// See NewConnID.
	ConnID string

	// Meter, if set, measures the pull while it runs.
	Meter *Meter
}

// Result totals one pull.
type Result struct {
	Target string
	HostID string

	// Accepted and Duplicate are as in protocol.Response.
	Accepted  int
	Duplicate int

	// Rejected counts samples that failed validation and were discarded.
	// The HTTP equivalent is a 4xx the agent must not retry: a payload that
	// is invalid now will be invalid next time, and holding it would block
	// every sample behind it.
	Rejected int

	// FirstRejection is why the first of them was.
	FirstRejection error

	// Cursor is the highest spool sequence number acked.
	Cursor uint64

	// Newest is when the newest sample so far was taken.
	Newest time.Time

	// The agent's backlog runs from after sequence number From to To, not
	// counting what is held already. Both are 0 if it doesn't say, as in the
	// plain format.
	From, To uint64

	// CaughtUp is set once the agent's backlog has been fully received.
	CaughtUp bool
}

// Answered is whether the agent has sent anything yet.
func (r *Result) Answered() bool { return r.To > 0 || r.HostID != "" || r.Rejected > 0 || r.CaughtUp }

// Offered is about how many samples there are to fetch, or 0 if unknown. There
// are fewer if the agent has thinned its backlog.
func (r *Result) Offered() uint64 { return r.To - min(r.From, r.To) }

// Percent is how much of what was offered has been saved. ok is false if that
// isn't known.
func (r *Result) Percent() (percent int, ok bool) {
	if r.Offered() == 0 {
		return 0, false
	}
	done := min(max(r.Cursor, r.From), r.To) - r.From
	return int(done * 100 / r.Offered()), true
}

func (r *Result) reject(n int, why error) {
	r.Rejected += n
	if r.FirstRejection == nil {
		r.FirstRejection = why
	}
}

// Run pulls from one agent. Without Follow it returns once the backlog is
// stored and acked; with Follow it returns when ctx is cancelled (with a nil
// error) or the session fails.
func Run(ctx context.Context, store Ingester, o Options) (Result, error) {
	res := Result{Target: o.Target}
	if o.AgentCommand == "" {
		o.AgentCommand = DefaultAgentCommand
	}
	if o.SSH == nil {
		o.SSH = DefaultSSH
	}
	if o.MaxClockSkew <= 0 {
		o.MaxClockSkew = 24 * time.Hour
	}
	if o.Stall <= 0 {
		o.Stall = DefaultStall
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	if o.Target != Local && (o.Target == "" || strings.HasPrefix(o.Target, "-")) {
		// A leading dash would be read by ssh as an option.
		return res, fmt.Errorf("invalid ssh destination %q", o.Target)
	}

	command := [2]string{o.Target, o.AgentCommand}
	if _, known := plainOnly.Load(command); known {
		err := connect(ctx, store, o, false, &res)
		return res, err
	}
	err := connect(ctx, store, o, true, &res)
	var refused *refusedError
	if !errors.As(err, &refused) {
		return res, err
	}
	o.Log.WarnContext(ctx, "the command that runs the offsite agent failed with "+packedFlag+"; trying without", slog.Any("err", err))
	res = Result{Target: o.Target}
	if err = connect(ctx, store, o, false, &res); res.HostID != "" || err == nil {
		plainOnly.Store(command, true)
	}
	return res, err
}

const DefaultStall = 2 * time.Minute

const packedFlag = "--packed"

// plainOnly has the targets and agent commands that failed when given
// packedFlag and worked without, so that a reconnecting follow needs only one
// connection each time. No j-mon-agent is among them, however old: they
// ignore flags they don't know. Wrappers around one may not.
var plainOnly sync.Map

// refusedError is a failure that may be due to packedFlag: the command ran and
// ended without a single frame or a word from the agent.
type refusedError struct{ error }

func (e *refusedError) Unwrap() error { return e.error }

var errStalled = errors.New("connected, but the offsite agent sent nothing")

// connect runs the agent once and receives from it until it ends.
func connect(ctx context.Context, store Ingester, o Options, packed bool, res *Result) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	remote := o.AgentCommand
	if o.Follow {
		remote += " --follow"
	}
	if packed {
		remote += " " + packedFlag
	}
	var cmd *exec.Cmd
	if o.Target == Local {
		cmd = exec.CommandContext(ctx, "sh", "-c", remote)
	} else {
		args := append(append([]string{}, o.SSH[1:]...), "--", o.Target, remote)
		cmd = exec.CommandContext(ctx, o.SSH[0], args...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr

	// Cancelling closes the agent's stdin, which is its signal to exit
	// cleanly; it is killed only if it ignores that.
	var closeOnce sync.Once
	closeStdin := func() { closeOnce.Do(func() { stdin.Close() }) }
	cmd.Cancel = func() error { closeStdin(); return nil }
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s: start: %w", o.Target, err)
	}

	received := o.Meter.reader(stdout)
	if !o.Follow {
		received = &stallReader{received, o.Stall, func() {
			cancel(errStalled)
			// Closing stdin is not enough if whatever hangs isn't reading it,
			// and Wait, which would kill it, comes only after this read.
			time.AfterFunc(cmd.WaitDelay, func() { _ = cmd.Process.Kill(); stdout.Close() })
		}}
	}
	heard, readErr := receive(ctx, o.Meter.ingester(store), o, received, stdin, closeStdin, res)
	closeStdin()
	// Drain whatever is left so Wait does not block on a full pipe.
	_, _ = io.Copy(io.Discard, received)
	waitErr := cmd.Wait()

	if errors.Is(context.Cause(ctx), errStalled) {
		return fmt.Errorf("%s: %w for %s%s", o.Target, errStalled, o.Stall, stderr.suffix())
	}
	fail := func(err error) error {
		if packed && !heard && ctx.Err() == nil && commandRan(waitErr) && !strings.Contains(stderr.suffix(), agentError) {
			return &refusedError{err}
		}
		return err
	}
	if readErr != nil {
		return fail(fmt.Errorf("%s: %w%s", o.Target, readErr, stderr.suffix()))
	}
	if ctx.Err() != nil && o.Follow {
		// A follow ends by being cancelled, and the agent's exit status
		// then is just the cancellation; that is success.
		return nil
	}
	if waitErr != nil {
		return fail(fmt.Errorf("%s: the connection ended: %w%s", o.Target, waitErr, stderr.suffix()))
	}
	if !res.CaughtUp {
		return fail(fmt.Errorf("%s: the connection ended before the whole backlog was sent%s", o.Target, stderr.suffix()))
	}
	return nil
}

// agentError begins what `j-mon-agent export` reports of its own failures.
const agentError = "j-mon-agent export: "

// commandRan reports whether a command that exited with err ran at all, as
// opposed to ssh failing (255) or the shell not finding it (126 and 127).
func commandRan(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err == nil
	}
	return !slices.Contains([]int{-1, 126, 127, 255}, exit.ExitCode())
}

// stallReader calls stalled if a read takes longer than limit. Time between
// reads is the collector's own.
type stallReader struct {
	io.Reader
	limit   time.Duration
	stalled func()
}

func (r *stallReader) Read(p []byte) (int, error) {
	timer := time.AfterFunc(r.limit, r.stalled)
	defer timer.Stop()
	return r.Reader.Read(p)
}

// parser parses a line with OTLP metrics in it. The request is nil if there
// are none, and the error is about the metrics alone.
type parser func(ctx context.Context, line []byte) (protocol.PullFrame, *protocol.Request, error)

var errNotFrame = errors.New("not a pull frame")

func newParser(log *slog.Logger) parser {
	fellBack := false
	return func(ctx context.Context, line []byte) (protocol.PullFrame, *protocol.Request, error) {
		frame, req, fastErr := protocol.ParseAgentFrame(line)
		if fastErr == nil {
			return frame, req, nil
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			return frame, nil, fmt.Errorf("%w: %w", errNotFrame, err)
		}
		if len(frame.Metrics) == 0 {
			return frame, nil, nil
		}
		if !fellBack {
			fellBack = true
			log.WarnContext(ctx, "reading this offsite agent's frames the slow way", slog.Any("reason", fastErr))
		}
		req, err := protocol.ParseRequest(frame.Metrics, "application/json")
		return frame, req, err
	}
}

// receive reads frames until the stream ends, storing and acking each. heard
// is whether there were any, even a part of one.
func receive(
	ctx context.Context,
	store Ingester,
	o Options,
	stdout io.Reader,
	stdin io.Writer,
	closeStdin func(),
	res *Result,
) (heard bool, err error) {
	r := bufio.NewReaderSize(stdout, 64<<10)
	parse := newParser(o.Log)
	packed := &packedReader{r: r, stdin: stdin, o: &o}
	var line []byte
	for {
		line, err = readLine(r, line[:0])
		if errors.Is(err, io.EOF) {
			return heard, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return heard, nil
			}
			return heard, fmt.Errorf("read: %w", err)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		frame, req, err := parse(ctx, line)
		if errors.Is(err, errNotFrame) {
			// Not a protocol stream at all, most often a login banner or a
			// shell rc file printing to stdout. Nothing after it can be
			// trusted to line up, so stop rather than guess. A connection cut
			// off part way through a line ends up here too.
			cut := line[len(line)-1] != '\n'
			heard = heard || cut || bytes.HasPrefix(line, []byte(`{"hello"`))
			return heard, fmt.Errorf("the server sent something that is %w (%.80q)", err, line)
		}
		if !heard && frame.Hello == nil {
			o.Log.InfoContext(ctx, "the offsite agent sends the plain format, which is larger")
		}
		heard = true

		switch {
		case frame.Hello != nil:
			if err := packed.answer(ctx, store, frame.Hello, res); err != nil {
				return heard, err
			}
			if o.OnProgress != nil {
				o.OnProgress(*res)
			}
			continue
		case frame.Damaged != "":
			o.Log.WarnContext(ctx, "the offsite agent set aside a damaged file; the samples in it are lost", slog.String("file", frame.Damaged))
			continue
		case frame.Packed != nil:
			samples, err := packed.read(ctx, &frame, parse)
			if err != nil {
				if ctx.Err() != nil {
					return heard, nil
				}
				return heard, err
			}
			if samples == nil {
				continue
			}
			for _, err := range samples.rejected {
				res.reject(1, err)
				o.Log.WarnContext(ctx, "discarded a sample that cannot be read", slog.Any("err", err))
			}
			err = storeFrame(ctx, store, o, samples.req, frame.Cursor, samples.first, samples.position, res)
			if err != nil {
				return heard, err
			}
		case req != nil || err != nil:
			if err != nil {
				// Acked past like any other invalid sample: an agent from
				// before or after a protocol change must not wedge its spool.
				res.reject(1, err)
				o.Log.WarnContext(ctx, "discarded a frame that is not OTLP metrics", slog.Any("err", err))
			} else if err := storeFrame(ctx, store, o, req, frame.Cursor, 0, nil, res); err != nil {
				return heard, err
			}
		case frame.CaughtUp && packed.resends > 0:
			// Said before the agent knew that it has to send some again.
			continue
		}

		if req != nil || err != nil || frame.Packed != nil {
			// Only now, with it committed, may the agent forget it.
			if frame.Cursor > 0 {
				if _, err := fmt.Fprintf(stdin, "ack %d\n", frame.Cursor); err != nil {
					return heard, fmt.Errorf("confirm: %w", err)
				}
				res.Cursor = frame.Cursor
			}
			if o.OnProgress != nil {
				o.OnProgress(*res)
			}
		}

		if frame.CaughtUp {
			res.CaughtUp = true
			if o.OnProgress != nil {
				o.OnProgress(*res)
			}
			if !o.Follow {
				// Closing stdin tells the agent the acks are all in; it
				// applies them and exits, which ends this loop with EOF.
				closeStdin()
			}
		}
	}
}

// storeFrame stores every host in one frame's OTLP request. What cannot be
// filed is counted as rejected. first is the sequence number of the oldest
// sample, or 0 if only the newest one's, cursor, is known. position, unless
// nil, is saved with the last of the samples.
func storeFrame(
	ctx context.Context,
	store Ingester,
	o Options,
	req *protocol.Request,
	cursor, first uint64,
	position *protocol.BacklogPosition,
	res *Result,
) error {
	reports, dropped := protocol.Decode(req)
	if dropped > 0 {
		res.reject(dropped, errors.New("no host.id or process.pid"))
		o.Log.WarnContext(ctx, "discarded resources with no host.id or process.pid", slog.Int("count", dropped))
	}
	if o.OnFirst != nil && res.HostID == "" {
		if at, n := oldest(reports); n > 0 {
			if first == 0 {
				first = cursor - min(cursor, n-1)
			}
			o.OnFirst(reports[0].Host.ID, at, first)
		}
	}
	for i := range reports {
		if i == len(reports)-1 {
			reports[i].Position = position
		}
		if err := storeReport(ctx, store, o, &reports[i], res); err != nil {
			return err
		}
	}
	if position != nil && len(reports) == 0 {
		return store.SaveBacklogPosition(ctx, position, o.Now())
	}
	return nil
}

// oldest returns the earliest sample time in reports and how many samples
// they hold.
func oldest(reports []protocol.Report) (at time.Time, n uint64) {
	for i := range reports {
		for _, s := range reports[i].Samples {
			if n == 0 || s.At.Before(at) {
				at = s.At
			}
			n++
		}
	}
	return at, n
}

// storeReport validates sample by sample, so one bad reading costs itself
// and not the batch it arrived in, then stores what is left.
func storeReport(ctx context.Context, store Ingester, o Options, r *protocol.Report, res *Result) error {
	if err := r.Host.Validate(); err != nil {
		// Every sample hangs off the host id; without a valid one nothing
		// can be filed, and the agent's configuration needs fixing.
		return fmt.Errorf("the offsite agent described its server wrongly: %w", err)
	}
	if res.HostID == "" {
		res.HostID = r.Host.ID
		if err := store.SaveHostTarget(ctx, r.Host.ID, o.Target, o.Now()); err != nil {
			// Only finding the host's logs depends on it; the samples matter more.
			o.Log.WarnContext(ctx, "ssh destination not recorded", slog.Any("err", err))
		}
	} else if res.HostID != r.Host.ID {
		return fmt.Errorf("server id changed during the connection from %q to %q", res.HostID, r.Host.ID)
	}

	horizon := o.Now().Add(o.MaxClockSkew)
	kept := r.Samples[:0]
	var firstErr error
	rejected := 0
	for i := range r.Samples {
		s := &r.Samples[i]
		err := s.Validate()
		if err == nil && s.At.After(horizon) {
			err = fmt.Errorf("stamped %s, more than %s ahead of the collector's clock; check the server's time sync",
				s.At.UTC().Format(time.RFC3339), o.MaxClockSkew)
		}
		if err != nil {
			rejected++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		kept = append(kept, *s)
	}
	if rejected > 0 {
		res.reject(rejected, firstErr)
		o.Log.WarnContext(ctx, "discarded invalid samples",
			slog.String("host", r.Host.ID),
			slog.Int("count", rejected),
			slog.Any("first", firstErr))
	}

	if len(kept) == 0 && r.Position != nil {
		return store.SaveBacklogPosition(ctx, r.Position, o.Now())
	}
	// Chunk to the protocol's batch limit; the agent stays under it, but
	// nothing on this side should depend on that.
	for len(kept) > 0 {
		n := min(len(kept), protocol.MaxSamplesPerReport)
		batch := protocol.Report{Host: r.Host, Samples: kept[:n]}
		newest := batch.Samples[n-1].At
		kept = kept[n:]
		if len(kept) == 0 {
			batch.Position = r.Position
		}
		resp, err := store.SaveReport(ctx, &batch, o.Now())
		if err != nil {
			return fmt.Errorf("save samples: %w", err)
		}
		res.Accepted += resp.Accepted
		res.Duplicate += resp.Duplicate
		res.Newest = newest
		o.Log.DebugContext(ctx, "report stored",
			slog.String("host", r.Host.ID),
			slog.Int("accepted", resp.Accepted),
			slog.Int("duplicate", resp.Duplicate))
	}
	return nil
}

// readLine reads one newline-terminated line of any length up to
// maxFrameBytes, appending it to line. A final line without a newline is
// returned as is.
func readLine(r *bufio.Reader, line []byte) ([]byte, error) {
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxFrameBytes {
			return nil, fmt.Errorf("frame exceeds %d bytes", maxFrameBytes)
		}
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return line, nil
		default:
			return nil, err
		}
	}
}

// tailBuffer keeps the last max bytes written to it: enough of ssh's or
// the agent's stderr to say why a session failed.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

// suffix renders the captured stderr for an error message, if any.
func (t *tailBuffer) suffix() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	text := strings.TrimSpace(string(t.buf))
	if text == "" {
		return ""
	}
	return ": " + text
}
