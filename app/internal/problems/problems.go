// Package problems decides what is wrong across every host.
//
// The rules are pure functions from stored readings to problems: they read
// no clock, database or terminal. That is what would let something other
// than a view run them, and compare two runs by Problem.ID.
//
// What a rule could not judge is reported as Unchecked, never as fine.
package problems

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/logs/errcount"
	"j-mon/internal/logs/requests"
	"j-mon/internal/query"
)

// Kind is which rule found a problem. Kinds are ordered by how much each
// explains: among equally severe problems, a host that can't be seen comes
// before one of its log counts.
type Kind string

const (
	KindSilent      Kind = "silent"
	KindUnreachable Kind = "unreachable"
	KindNotPulled   Kind = "not-pulled"
	KindServiceDown Kind = "service-down"
	KindDiskBytes   Kind = "disk-bytes"
	KindDiskInodes  Kind = "disk-inodes"
	KindRestarts    Kind = "service-restarts"
	KindOOM         Kind = "service-oom"
	KindMemory      Kind = "memory"
	KindSwap        Kind = "swap"
	KindServiceMem  Kind = "service-memory"
	KindSteal       Kind = "steal"
	KindIowait      Kind = "iowait"
	KindCPU         Kind = "cpu"
	KindNet         Kind = "net"
	KindRouteErrors Kind = "route-errors"
	KindLogErrors   Kind = "log-errors"
	KindErrorBurst  Kind = "error-burst"
	KindSlowRoute   Kind = "slow-route"
	KindGap         Kind = "gap"

	// These are about j-mon itself.
	KindLostSamples Kind = "lost-samples"
	KindBacklog     Kind = "backlog"
	KindPulls       Kind = "pulls"
)

var kindOrder = []Kind{
	KindSilent, KindUnreachable, KindPulls, KindNotPulled, KindServiceDown, KindDiskBytes, KindDiskInodes,
	KindRestarts, KindOOM, KindMemory, KindSwap, KindServiceMem, KindSteal, KindIowait, KindCPU,
	KindNet, KindRouteErrors, KindLogErrors, KindErrorBurst, KindSlowRoute, KindGap,
	KindLostSamples, KindBacklog,
}

type Problem struct {
	// ID is the same for the same problem on every run, whatever its figures
	// or severity have become.
	ID   string
	Kind Kind

	// Severity is grade.Warn or grade.Crit.
	Severity grade.Level

	// Host is the host id, or the pull target if no host ever answered there.
	Host    string
	Subject string
	Detail  string

	// Since is when it began, or zero if unknown. OrEarlier means it was
	// already so in the oldest reading looked at.
	Since     time.Time
	OrEarlier bool
}

// ShortID is a form of a Problem.ID that is easy to type. Two problems can
// share one, though that is unlikely.
func ShortID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:5]
}

type Unchecked struct {
	Host string
	// What is the part that was not checked, or empty for the whole host.
	What string
	Why  string

	// Routine means that a Checked says it too, and that nothing needs doing.
	Routine bool
}

type Host struct {
	Status query.HostStatus

	// Services covers the ServiceWindow before the newest sample, and Disks
	// the DiskWindow. If one could not be read, its Unread says why.
	Services       []query.ServiceSeries
	ServicesUnread string
	Disks          []query.FilesystemSeries
	DisksUnread    string

	// AgentChanges covers the samples received within AgentWindow. If it could
	// not be read, AgentUnread says why.
	AgentChanges []query.AgentReading
	AgentUnread  string

	// Logs is what they said at LogsAt, or nil if that isn't known, which
	// LogsUnread may explain.
	Logs       *errcount.Counts
	LogsAt     time.Time
	LogsUnread string
	// Requests covers RequestsRecent and RequestsEarlier for each service
	// whose logs have requests. It is read along with Logs.
	Requests []requests.Periods
}

type Facts struct {
	Now   time.Time
	Hosts []Host
	// Targets is how pulling each agent is going. A host with none is not
	// known to have been asked for anything.
	Targets []query.TargetStatus
	// Pulls is the history of pulls, newest first. If it could not be read,
	// PullsUnread says why.
	Pulls       []query.Pull
	PullsUnread string
}

type Report struct {
	// Problems are worst first.
	Problems  []Problem
	Unchecked []Unchecked
	// Checked is what was judged and is fine.
	Checked []Checked

	// Bursts are short runs of errors in the logs, newest first. Most are over,
	// so they don't count as problems.
	Bursts []Problem

	// Muted are problems and bursts the user asked not to be shown. Check leaves it empty.
	Muted []Problem

	// Seen counts the hosts whose present state is known, and Unseen the
	// hosts and pull targets where it isn't.
	Seen, Unseen int
	// Old counts those of Unseen that were judged by their newest samples, which
	// are too old to say how the host is now.
	Old int
	// SeenHosts are the ones that Seen and Old count.
	SeenHosts []SeenHost
	// LogsAt is when the logs were read, for the host where that was longest
	// ago, or zero if none were.
	LogsAt time.Time
}

// Clear reports whether nothing is wrong that isn't muted, and every host was seen.
func (r *Report) Clear() bool { return len(r.Problems) == 0 && r.Unseen == 0 && r.Seen > 0 }

func Check(f Facts) Report {
	var r Report
	judged := r.checkReporting(f)
	r.Seen, r.SeenHosts = len(judged)-r.Old, seenHosts(judged)
	emptied := emptied(f.Pulls)
	r.checkPulls(f, emptied)
	agent := func(h *Host) ([]Problem, []Unchecked) { return agent(h, emptied[h.Status.Host.ID]) }
	for _, h := range judged {
		id := h.Status.Host.ID
		if h.Logs != nil && (r.LogsAt.IsZero() || h.LogsAt.Before(r.LogsAt)) {
			r.LogsAt = h.LogsAt
		}
		for _, area := range []struct {
			what    string
			rule    func(*Host) ([]Problem, []Unchecked)
			checked func(*Host, []Unchecked) string
		}{
			{"load", load, loadChecked},
			{"disks", disks, disksChecked},
			{"services", services, servicesChecked},
			{"network", network, networkChecked},
			{"offsite agent", agent, agentChecked},
			{"logs", logErrors, logsChecked},
		} {
			found, unchecked := area.rule(h)
			asOf := ""
			if area.what == "logs" {
				asOf = logsAge(h, f.Now)
			}
			for i := range found {
				found[i].Detail += asOf
			}
			r.Problems = append(r.Problems, found...)
			r.Unchecked = append(r.Unchecked, unchecked...)
			if len(found) > 0 || area.what == "offsite agent" && r.collectingHasProblem(id) {
				continue
			}
			if result := area.checked(h, unchecked); result != "" {
				r.Checked = append(r.Checked, Checked{id, area.what, result + asOf})
			}
		}
		r.checkRequests(h, logsAge(h, f.Now))
	}
	for _, h := range judged {
		r.Bursts = append(r.Bursts, errorBursts(h, f.Now)...)
	}
	slices.SortStableFunc(r.Problems, worstFirst)
	slices.SortStableFunc(r.Bursts, func(a, b Problem) int { return b.Since.Compare(a.Since) })
	return r
}

func worstFirst(a, b Problem) int {
	return cmp.Or(
		cmp.Compare(b.Severity, a.Severity),
		cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)),
		cmp.Compare(a.Host, b.Host),
		cmp.Compare(a.Subject, b.Subject),
		cmp.Compare(a.ID, b.ID),
	)
}

// firstSeen dates a problem from the first event seen in a window. An event
// near the window's start suggests that there were others before it.
func (p *Problem) firstSeen(first, windowStart time.Time, window time.Duration) {
	p.Since = first
	p.OrEarlier = first.Sub(windowStart) < window/4
}

// newProblem identifies a problem by its kind, host and key, which is
// whatever tells apart the host's subjects of that kind.
func newProblem(kind Kind, severity grade.Level, host, key, subject, detail string) Problem {
	return Problem{
		ID:       string(kind) + "/" + url.PathEscape(host) + "/" + url.PathEscape(key),
		Kind:     kind,
		Severity: severity,
		Host:     host,
		Subject:  subject,
		Detail:   detail,
	}
}
