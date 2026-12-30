package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"j-mon/internal/logs/logcheck"
	"j-mon/internal/logs/requests"
	"j-mon/internal/problems"
	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

var logWindows = logcheck.Windows{
	ErrorsRecent: problems.LogRecent, ErrorsEarlier: problems.LogEarlier,
	Requests: problems.RequestsRecent + problems.RequestsEarlier,
}

// PullLogs reads the logs of every server that outcomes says was just pulled,
// and saves what problems needs of them. A server whose logs can't be read is
// only reported: its samples are still good.
func PullLogs(ctx context.Context, store *storage.Store, outcomes []query.TargetStatus, p *progress.Progress, report io.Writer) error {
	report = p.Around(report)
	slots := make(chan struct{}, maxHostReads)
	errs := make([]error, len(outcomes))
	var wg sync.WaitGroup
	for i, t := range outcomes {
		if t.LastSuccess == nil || t.HostID == "" {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			started := time.Now()
			host, err := store.Host(ctx, t.HostID, 1)
			if errors.Is(err, query.ErrNoHost) {
				return // It has yet to send a sample.
			}
			if err != nil {
				errs[i] = err
				return
			}
			_, unread, err := readLogs(ctx, store, t.Target, host, started, p)
			switch {
			case err != nil:
				errs[i] = err
			case unread != "":
				fmt.Fprintf(report, "could not read the logs of %s: %s\n", t.HostID, unread)
			default:
				fmt.Fprintf(report, "read the logs of %s in %.1fs\n", t.HostID, time.Since(started).Seconds())
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// readLogs reads a host's logs over ssh from target, only as far back as is not
// yet in store, and saves the result there. store may be nil. unread is why they
// could not be read.
func readLogs(ctx context.Context, store *storage.Store, target string, host *query.HostStatus, now time.Time, p *progress.Progress) (check *logcheck.Snapshot, unread string, err error) {
	id := host.Host.ID
	var prior *logcheck.Snapshot
	if store != nil {
		if prior, err = store.LogCheck(ctx, id); err != nil {
			return nil, "", err
		}
	}
	ssh := pull.DefaultSSH
	if target == pull.Local {
		ssh = nil
	}
	reading := startLogReading(p, id)
	defer reading.row.End()
	check, err = logcheck.Read(ctx, requests.Host{SSH: ssh, Target: target}, now, logWindows, ServicesOf(host), prior, reading.requests)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		unread = strings.Join(strings.Fields(err.Error()), " ")
		if store != nil && (prior == nil || prior.Errors == nil) {
			err = store.SaveLogCheck(ctx, id, &logcheck.Snapshot{At: now, Unread: unread})
			return nil, unread, err
		}
		return nil, unread, nil
	}
	if store != nil {
		err = store.SaveLogCheck(ctx, id, check)
	}
	return check, "", err
}
