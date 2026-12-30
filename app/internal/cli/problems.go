package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/logs/errcount"
	"j-mon/internal/logs/logcheck"
	"j-mon/internal/mute"
	"j-mon/internal/problems"
	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
	"j-mon/internal/view"
)

// maxHostReads is how many hosts are read, or reached over ssh, at once.
const maxHostReads = 4

// collectorTooOld is why a remote collector answers 404 for a host it has
// just listed.
const collectorTooOld = "the remote collector is too old to serve it"

type ProblemReader struct {
	Source  query.Source
	History int
	// Server limits the check to one, by host id or pull target, if set.
	Server string
	// Remote says that Source is a collector on another computer, whose
	// "local" is not this one.
	Remote bool
	// Pulled is how this command's own pulling is going, if it does any. It
	// stands in for what the source has recorded of the same targets.
	Pulled func() []query.TargetStatus
	// Store is this computer's database, which has what each host's logs said
	// when last read. It is nil if Source is a collector on another computer.
	Store *storage.Store
	// Logs reads each host's logs now, over ssh, rather than going by Store. How
	// that is going is shown on Stderr.
	Logs   bool
	Stderr io.Writer
	// Hides picks services whose logs are not a finding, if set. Source leaves
	// them out of everything else.
	Hides     func(service string) bool
	ShowMuted bool
	JSON      bool
}

func Problems(ctx context.Context, r ProblemReader, out io.Writer) (problems.Report, error) {
	report, err := r.check(ctx)
	if err != nil {
		return report, err
	}
	if err := mute.SaveShown(&report, time.Now()); err != nil {
		fmt.Fprintf(r.Stderr, "These problems can't be muted by ID: %v\n", err)
	}
	return report, r.show(out, report, displayOptions(out))
}

func WatchProblems(ctx context.Context, r ProblemReader, out io.Writer, interval time.Duration, header func() string) error {
	return redraw(ctx, out, interval, header, func(w io.Writer, o view.Options) error {
		report, err := r.check(ctx)
		if err != nil {
			return err
		}
		// A failure isn't worth a message on every redraw: `mute` will say that it
		// doesn't know the ID.
		_ = mute.SaveShown(&report, time.Now())
		return r.show(w, report, o)
	})
}

func (r *ProblemReader) show(w io.Writer, report problems.Report, o view.Options) error {
	if r.JSON {
		return view.ProblemsJSON(w, report)
	}
	return view.Problems(w, report, view.ProblemOptions{CanPull: r.Store != nil, ShowMuted: r.ShowMuted, Server: r.Server}, o)
}

func Mutes(out io.Writer, mutes mute.Mutes) error {
	return view.Mutes(out, mutes, displayOptions(out))
}

func (r *ProblemReader) check(ctx context.Context) (problems.Report, error) {
	statuses, err := r.Source.Overview(ctx, r.History)
	if err != nil {
		return problems.Report{}, err
	}
	targets, err := r.Source.Targets(ctx)
	if err != nil {
		return problems.Report{}, err
	}
	if r.Pulled != nil {
		targets = replaceTargets(targets, r.Pulled())
	}
	pullFilter := query.PullFilter{Limit: query.MaxPulls}
	if r.Server != "" {
		statuses, targets = onlyServer(r.Server, statuses, targets)
		if len(statuses)+len(targets) == 0 {
			return problems.Report{}, noServer(r.Server)
		}
		pullFilter.Server = r.Server
		if len(statuses) > 0 {
			pullFilter.Server = statuses[0].Host.ID
		}
	}

	facts := problems.Facts{Now: time.Now(), Hosts: make([]problems.Host, len(statuses)), Targets: targets}
	facts.Pulls, err = r.Source.Pulls(ctx, pullFilter)
	if errors.Is(err, query.ErrNoPullHistory) {
		facts.PullsUnread = err.Error()
	} else if err != nil {
		return problems.Report{}, err
	}
	var p *progress.Progress
	if r.Logs {
		p = progress.Start(r.Stderr)
		defer p.End()
	}
	errs := make([]error, len(statuses))
	slots := make(chan struct{}, maxHostReads)
	var wg sync.WaitGroup
	for i := range statuses {
		h := &facts.Hosts[i]
		h.Status = statuses[i]
		// One that has gone quiet while it was being pulled is not judged.
		stale := facts.Now.Sub(h.Status.LastSeen) > grade.StaleAfter
		pulling := slices.ContainsFunc(targets, func(t query.TargetStatus) bool { return t.HostID == h.Status.Host.ID })
		if h.Status.Latest() == nil || stale && pulling {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = r.readHost(ctx, h, facts.Now, targets, p)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return problems.Report{}, err
	}
	report := problems.Check(facts)
	mutes, err := mute.Load(facts.Now)
	if err != nil {
		return problems.Report{}, err
	}
	mutes.Filter(&report)
	return report, nil
}

// onlyServer picks what is known of the server called name: a host id, or a pull
// target, which may never have answered.
func onlyServer(name string, hosts []query.HostStatus, targets []query.TargetStatus) ([]query.HostStatus, []query.TargetStatus) {
	id := ""
	for i := range targets {
		if targets[i].Target == name {
			id = targets[i].HostID
		}
	}
	for i := range hosts {
		if hosts[i].PulledFrom == name {
			id = hosts[i].Host.ID
		}
	}
	// A host id comes last, to win over a target of the same name.
	for i := range hosts {
		if hosts[i].Host.ID == name {
			id = name
		}
	}
	var itsHost []query.HostStatus
	for i := range hosts {
		if hosts[i].Host.ID == id {
			itsHost = append(itsHost, hosts[i])
		}
	}
	var itsTargets []query.TargetStatus
	for _, t := range targets {
		if t.HostID == id && id != "" || t.Target == name && id == "" {
			itsTargets = append(itsTargets, t)
		}
	}
	return itsHost, itsTargets
}

// replaceTargets is recorded with the statuses in pulled taking the place of
// those for the same targets.
func replaceTargets(recorded, pulled []query.TargetStatus) []query.TargetStatus {
	ours := map[string]bool{}
	for i := range pulled {
		ours[pulled[i].Target] = true
	}
	out := pulled
	for _, t := range recorded {
		if !ours[t.Target] {
			out = append(out, t)
		}
	}
	return out
}

// maxServiceReadings covers problems.ServiceWindow at one reading a second.
const maxServiceReadings = int(problems.ServiceWindow / time.Second)

func (r *ProblemReader) readHost(ctx context.Context, h *problems.Host, now time.Time, targets []query.TargetStatus, p *progress.Progress) error {
	id, newest := h.Status.Host.ID, h.Status.Latest().At

	var err error
	h.Services, err = r.Source.ServiceHistory(ctx, id, query.ServiceFilter{
		From: newest.Add(-problems.ServiceWindow), Limit: maxServiceReadings,
	})
	if errors.Is(err, query.ErrNoHost) {
		h.ServicesUnread = collectorTooOld
	} else if err != nil {
		return err
	}

	h.Disks, err = r.Source.FilesystemHistory(ctx, id, query.FilesystemFilter{
		From: newest.Add(-problems.DiskWindow), To: newest, Points: problems.DiskPoints,
	})
	if errors.Is(err, query.ErrNoHost) {
		h.DisksUnread = collectorTooOld
	} else if err != nil {
		return err
	}

	h.AgentChanges, err = r.Source.AgentChanges(ctx, id, now.Add(-problems.AgentWindow))
	if errors.Is(err, query.ErrNoHost) {
		h.AgentUnread = collectorTooOld
	} else if err != nil {
		return err
	}

	if !r.Logs {
		return r.savedLogs(ctx, h)
	}
	target, known := sshTarget(&h.Status, now, targets)
	if !known {
		h.LogsUnread = "the ssh destination it is pulled from isn't known"
		return nil
	}
	isCollectorsComputer := r.Remote && target == pull.Local
	if isCollectorsComputer {
		h.LogsUnread = "it is the computer the collector runs on, and its ssh destination isn't known here"
		return nil
	}
	check, unread, err := readLogs(ctx, r.Store, target, &h.Status, now, p)
	if err != nil {
		return err
	}
	h.LogsUnread = unread
	r.useLogs(h, check)
	return nil
}

// savedLogs gives h what its logs said when they were last read.
func (r *ProblemReader) savedLogs(ctx context.Context, h *problems.Host) error {
	if r.Store == nil {
		return nil
	}
	check, err := r.Store.LogCheck(ctx, h.Status.Host.ID)
	if err != nil {
		return err
	}
	if check != nil {
		h.LogsUnread = check.Unread
	}
	r.useLogs(h, check)
	return nil
}

func (r *ProblemReader) useLogs(h *problems.Host, check *logcheck.Snapshot) {
	if check == nil || check.Errors == nil {
		return
	}
	hidden := func(service string) bool { return r.Hides != nil && r.Hides(service) }
	h.Logs, h.LogsAt = check.Errors, check.At
	h.Logs.Services = slices.DeleteFunc(h.Logs.Services, func(s errcount.Service) bool { return hidden(s.Service) })
	for i := range check.Requests {
		p := check.Requests[i].Periods(check.At, problems.RequestsRecent, problems.RequestsEarlier)
		if !hidden(p.Service) && !p.Empty() {
			h.Requests = append(h.Requests, p)
		}
	}
}

// logReading is the progress row for one server's logs.
type logReading struct {
	row     *progress.Row
	server  string
	started time.Time

	mu          sync.Mutex
	done, total int // of the services whose requests are read; total is 0 before that
}

func startLogReading(p *progress.Progress, server string) *logReading {
	l := &logReading{server: server, started: time.Now()}
	l.row = p.Row(l.text)
	return l
}

func (l *logReading) requests(done, total int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done, l.total = done, total
}

func (l *logReading) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	what := "checking recent logs for errors"
	if l.total > 0 {
		what = fmt.Sprintf("checking request history, %d of %d services done", l.done, l.total)
	}
	return l.server + ": " + what + ", " + progress.Elapsed(l.started)
}

// sshTarget is where the host is pulled from, preferring a target that works. A
// one-shot pull isn't among targets, but the host itself says where that was.
func sshTarget(h *query.HostStatus, now time.Time, targets []query.TargetStatus) (target string, known bool) {
	for i := range targets {
		t := &targets[i]
		if t.HostID == h.Host.ID && (!known || t.State(now) == query.TargetLive) {
			target, known = t.Target, true
		}
	}
	if !known {
		return h.PulledFrom, h.PulledFrom != ""
	}
	return target, true
}
