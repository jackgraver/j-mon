package startup

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/query"
)

// Exit statuses of `problems -exit-code`, clear of those every command has.
const (
	exitProblems  = 4
	exitUnchecked = 5
)

func (o *problemsOpts) Validate(*jcli.Call) error {
	if o.Watch && (o.Logs || o.ExitCode || o.IsJSON()) {
		return errors.New("-watch can't be combined with -logs, -exit-code or -o json")
	}
	return o.Check()
}

func problems(ctx context.Context, c *jcli.Call, o *problemsOpts) error {
	hides, err := o.hides()
	if err != nil {
		return err
	}
	server := ""
	if len(c.Args) > 0 {
		server = c.Args[0]
	}
	pullsKnown := o.Pull == pullKnown
	src, store, closeSrc, err := openSource(ctx, &o.displayOpts)
	if err != nil {
		return err
	}
	defer closeSrc()
	if pullsKnown && server != "" && store != nil {
		known, err := store.HostTargets(ctx)
		if err != nil {
			return err
		}
		if target := query.Destinations(known, []string{server})[0]; slices.Contains(o.targets(), target) {
			o.Pull = target
		}
	}
	reader := cli.ProblemReader{
		Server: server, Store: store,
		Source: src, History: o.History, Remote: o.Remote != "",
		Logs: o.Logs, Hides: hides, ShowMuted: o.All, JSON: o.IsJSON(), Stderr: c.Stderr,
	}

	if o.Watch {
		var header func() string
		if targets := o.targets(); len(targets) > 0 {
			file, closeFile := o.openLog(c.Stderr)
			defer closeFile()
			log := slog.New(file)
			followers := cli.StartFollowing(ctx, store, targets, o.pullOptions(log), log)
			defer followers.Stop()
			header, reader.Pulled = followers.Status, followers.Targets
		}
		return cli.WatchProblems(ctx, reader, c.Stdout, o.Interval, header)
	}

	pulled, err := pullFirst(ctx, &o.displayOpts, store, !o.Logs, c.Stderr)
	if err != nil {
		return err
	}
	reader.Pulled = func() []query.TargetStatus { return pulled }
	report, err := cli.Problems(ctx, reader, c.Stdout)
	switch {
	case err != nil || !o.ExitCode || report.Clear():
		return err
	case len(report.Problems) > 0:
		return &jcli.ExitError{Code: exitProblems, Err: jcli.ErrShown}
	}
	return &jcli.ExitError{Code: exitUnchecked, Err: jcli.ErrShown}
}
