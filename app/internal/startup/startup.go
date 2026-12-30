// Package startup wires up j-mon: app.go declares the command line, and this
// file runs the metrics and collecting commands. The logs command is package
// logs.
package startup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/client"
	"j-mon/internal/config"
	"j-mon/internal/logfile"
	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

// Version is j-mon's own version.
const Version = "0.1.0"

// DefaultWatchInterval is half the default sampling interval, so a new sample
// is never on screen late by more than that. Redrawing much faster than samples
// arrive just burns cycles on identical frames.
const DefaultWatchInterval = 5 * time.Second

// Run executes the command line and exits the process.
func Run() {
	app, err := newApp(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "j-mon: %v\n", err)
		os.Exit(1)
	}
	app.Main()
}

func serve(ctx context.Context, c *jcli.Call, o *serveOpts) error {
	cfg := config.Config{
		Addr:           o.Addr,
		DBPath:         o.DBPath,
		Token:          o.Token,
		AllowAnonymous: o.AllowAnonymous,
		Retention:      time.Duration(o.Retention),
		PruneInterval:  o.PruneInterval,
		Pull:           config.SplitTargets(o.Pull),
		AgentCommand:   o.AgentCommand,
	}
	if o.Pull == pullKnown {
		return errors.New("serve needs its servers named: -pull (or J_MON_PULL) can't be \"known\" here")
	}
	if len(cfg.Pull) > 0 {
		// Read here because serve has no -remote flag to declare it on.
		if err := refuseSecondCollector(os.Getenv("J_MON_REMOTE")); err != nil {
			return err
		}
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if len(cfg.Pull) > 0 && exists(cfg.DBPath) {
		var err error
		if cfg.Pull, err = destinationsIn(ctx, cfg.DBPath, cfg.Pull); err != nil {
			return err
		}
	}

	level := slog.LevelInfo
	if o.Verbose {
		level = slog.LevelDebug
	}
	stderr := slog.NewTextHandler(c.Stderr, &slog.HandlerOptions{Level: level})
	file, closeFile := o.openLog(c.Stderr)
	defer closeFile()

	// Requests stay out of the file: an app or agent that pushes makes one
	// every few seconds.
	return cli.Serve(ctx, cfg, slog.New(logfile.Tee(stderr, file)), slog.New(stderr))
}

func status(ctx context.Context, c *jcli.Call, o *printOpts) error {
	src, closeSrc, err := pulledSource(ctx, &o.displayOpts, c.Stderr)
	if err != nil {
		return err
	}
	defer closeSrc()
	if o.IsJSON() {
		return cli.StatusJSON(ctx, src, c.Stdout, o.History, o.Remote != "")
	}
	if err := cli.Status(ctx, src, c.Stdout, o.History); err != nil {
		return err
	}
	if o.Remote != "" {
		return cli.TargetProblems(ctx, src, c.Stdout)
	}
	return nil
}

func host(ctx context.Context, c *jcli.Call, o *printOpts) error {
	src, closeSrc, err := pulledSource(ctx, &o.displayOpts, c.Stderr)
	if err != nil {
		return err
	}
	defer closeSrc()
	id, err := serverID(ctx, src, c.Args[0])
	if err != nil {
		return err
	}
	return cli.Host(ctx, src, c.Stdout, id, o.History, o.IsJSON())
}

// watch redraws the overview until interrupted.
func watch(ctx context.Context, c *jcli.Call, o *watchOpts) error {
	src, store, closeSrc, err := openSource(ctx, &o.displayOpts)
	if err != nil {
		return err
	}
	defer closeSrc()

	var header func() string
	if targets := o.targets(); len(targets) > 0 {
		// The screen is redrawn wholesale, so session failures go in the
		// header rather than to stderr, which would be painted over.
		file, closeFile := o.openLog(c.Stderr)
		defer closeFile()
		log := slog.New(file)
		followers := cli.StartFollowing(ctx, store, targets, o.pullOptions(log), log)
		defer followers.Stop()
		header = followers.Status
	}

	if o.Remote != "" {
		header = func() string { return cli.TargetSummary(ctx, src) }
	}

	return cli.Watch(ctx, src, c.Stdout, o.History, o.Interval, header)
}

func (o *agentOpts) pullOptions(log *slog.Logger) pull.Options {
	return pull.Options{AgentCommand: o.AgentCommand, Log: log}
}

// pulledSource is openSource, brought up to date first if o says to pull.
func pulledSource(ctx context.Context, o *displayOpts, stderr io.Writer) (query.Source, func(), error) {
	src, store, closeSrc, err := openSource(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	if _, err := pullFirst(ctx, o, store, false, stderr); err != nil {
		closeSrc()
		return nil, nil, err
	}
	return src, closeSrc, nil
}

// pullFirst brings the database up to date before a one-shot view. Hosts
// that cannot be reached are reported and the view is shown anyway: their
// rows are graded stale, which is itself the answer. It returns how each
// target went.
//
// logs is whether to read their logs too, which only problems uses.
func pullFirst(ctx context.Context, o *displayOpts, store *storage.Store, logs bool, stderr io.Writer) ([]query.TargetStatus, error) {
	targets := o.targets()
	if len(targets) == 0 {
		return nil, nil
	}
	file, closeFile := o.openLog(stderr)
	defer closeFile()
	p := progress.Start(stderr)
	log := slog.New(logfile.Tee(slog.NewTextHandler(p, &slog.HandlerOptions{Level: slog.LevelWarn}), file))
	pulled, err := cli.PullEach(ctx, store, targets, o.pullOptions(log), slog.New(file), p, stderr)
	pruneErr := prune(ctx, store, time.Duration(o.Retention), p)
	var logsErr error
	if logs {
		logsErr = cli.PullLogs(ctx, store, pulled, p, stderr)
	}
	p.End()
	if err != nil {
		fmt.Fprintf(stderr, "showing what was already stored: %v\n", err)
	}
	if pruneErr != nil {
		return nil, pruneErr
	}
	if logsErr != nil {
		return nil, logsErr
	}
	fmt.Fprintln(stderr)
	return pulled, nil
}

// pullCommand fetches from agents and stores what they send, without
// displaying it.
func pullCommand(ctx context.Context, c *jcli.Call, o *pullOpts) error {
	targets := c.Args
	if len(targets) == 0 {
		// Read here because pull has no -pull flag to declare it on.
		targets = config.SplitTargets(os.Getenv("J_MON_PULL"))
	}
	useKnown := len(targets) == 0 || len(c.Args) == 0 && targets[0] == pullKnown

	if err := refuseSecondCollector(os.Getenv("J_MON_REMOTE")); err != nil {
		return err
	}

	if useKnown && !exists(o.DBPath) {
		return errNoneKnown(o.DBPath)
	}

	level := slog.LevelWarn
	if o.Verbose {
		level = slog.LevelDebug
	}
	file, closeFile := o.openLog(c.Stderr)
	defer closeFile()
	p := progress.Start(c.Stderr)
	defer p.End()
	log := slog.New(logfile.Tee(slog.NewTextHandler(p, &slog.HandlerOptions{Level: level}), file))

	store, err := storage.Open(o.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if useKnown {
		if targets, err = knownTargets(ctx, store, o.DBPath); err != nil {
			return err
		}
	}
	servers, err := store.HostTargets(ctx)
	if err != nil {
		return err
	}
	targets = query.Destinations(servers, targets)
	if err := prune(ctx, store, time.Duration(o.Retention), p); err != nil {
		return err
	}

	if !o.Follow {
		pulled, err := cli.PullEach(ctx, store, targets, o.pullOptions(log), slog.New(file), p, c.Stdout)
		if logsErr := cli.PullLogs(ctx, store, pulled, p, c.Stdout); err == nil {
			err = logsErr
		}
		if hint := knownServersHint(servers, targets); hint != "" {
			return jcli.WithHint(err, hint)
		}
		return err
	}

	followers := cli.StartFollowing(ctx, store, targets, o.pullOptions(log), log)
	defer followers.Stop()
	fmt.Fprintf(c.Stderr, "keeping a live connection to %s, saving to %s; ctrl-c to stop\n", strings.Join(targets, ", "), o.DBPath)
	sweep := time.NewTicker(time.Minute)
	defer sweep.Stop()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	last, said := "", time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-check.C:
			status := followers.Status()
			if status == last || !followers.Settled() && time.Since(said) < catchUpEvery {
				continue
			}
			fmt.Fprintln(p, status)
			last, said = status, time.Now()
		case <-sweep.C:
			if err := cli.Prune(ctx, store, time.Duration(o.Retention)); err != nil && ctx.Err() == nil {
				log.Error("prune", slog.Any("err", err))
			}
		}
	}
}

// catchUpEvery is how often pull -follow says how catching up is going.
const catchUpEvery = 5 * time.Second

func prune(ctx context.Context, store *storage.Store, retention time.Duration, p *progress.Progress) error {
	started := time.Now()
	row := p.Row(func() string {
		return "removing samples older than " + retention.String() + ", " + progress.Elapsed(started)
	})
	defer row.End()
	return cli.Prune(ctx, store, retention)
}

// refuseSecondCollector fails if remote says another collector is in use.
// Pulling here as well would take samples that collector then never sees.
func refuseSecondCollector(remote string) error {
	if remote == "" {
		return nil
	}
	return fmt.Errorf("refusing to pull while reading the collector at %s: offsite agents delete samples once pulled, "+
		"so they would land in this computer's database and be missing from that one. "+
		"Unset J_MON_PULL (or pass -pull ''), or unset J_MON_REMOTE to collect here instead", remote)
}

// pullKnown is what -pull is set to when given alone: pull from every server
// this database has been filled from before.
const pullKnown = "known"

func knownTargets(ctx context.Context, store *storage.Store, dbPath string) ([]string, error) {
	servers, err := store.HostTargets(ctx)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, errNoneKnown(dbPath)
	}
	targets := make([]string, len(servers))
	for i, s := range servers {
		targets[i] = s.Target
	}
	return targets, nil
}

func errNoneKnown(dbPath string) error {
	return fmt.Errorf("no servers to pull from: none has been pulled into %s yet, so name one, "+
		"e.g. `j-mon pull jack@203.0.113.7`", dbPath)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// openSource resolves where the display commands read from: a remote
// collector if asked, otherwise the local database. The store is returned
// separately (nil for a remote) because pulling writes to it. If o says to pull
// from the known servers, their destinations replace that in o.
func openSource(ctx context.Context, o *displayOpts) (query.Source, *storage.Store, func(), error) {
	hides, err := o.hides()
	if err != nil {
		return nil, nil, nil, err
	}
	if o.Remote != "" {
		if len(o.targets()) > 0 {
			return nil, nil, nil, refuseSecondCollector(o.Remote)
		}
		c, err := client.New(o.Remote, o.Token)
		if err != nil {
			return nil, nil, nil, err
		}
		return query.HideServices(c, hides), nil, func() {}, nil
	}

	// storage.Open would happily create an empty database here, which would
	// report "no hosts" for what is really a wrong path. Pulling is the
	// exception: then an empty database is about to be filled.
	missing := !exists(o.DBPath)
	if missing && o.Pull == pullKnown {
		return nil, nil, nil, errNoneKnown(o.DBPath)
	}
	if missing && len(o.targets()) == 0 {
		return nil, nil, nil, fmt.Errorf("no database at %s: collect from a server with `pull` or -pull, "+
			"start an always-on collector with `serve`, or point somewhere else with -db or -remote", o.DBPath)
	}

	store, err := storage.Open(o.DBPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if o.Pull == pullKnown {
		known, err := knownTargets(ctx, store, o.DBPath)
		if err != nil {
			store.Close()
			return nil, nil, nil, err
		}
		o.Pull = strings.Join(known, ",")
	} else if targets := o.targets(); len(targets) > 0 {
		servers, err := store.HostTargets(ctx)
		if err != nil {
			store.Close()
			return nil, nil, nil, err
		}
		o.Pull = strings.Join(query.Destinations(servers, targets), ",")
	}
	return query.HideServices(store, hides), store, func() { store.Close() }, nil
}
