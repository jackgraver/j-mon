// Package journal reads a host's journal by running `j-mon-agent logs` there.
package journal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"j-mon/internal/logs/load"
)

// Query is what to ask the agent for.
type Query struct {
	// Since is anything journalctl --since takes.
	Since string
	// Lines keeps only the newest so many, if above 0.
	Lines int
	// Sources are the services to read, or none for everything.
	Sources []string
}

// Args is the agent's command line for q.
func (q Query) Args() []string {
	args := []string{"j-mon-agent", "logs"}
	if q.Since != "" {
		args = append(args, "--since", q.Since)
	}
	if q.Lines > 0 {
		args = append(args, "--lines", strconv.Itoa(q.Lines))
	}
	for _, s := range q.Sources {
		args = append(args, "--source", s)
	}
	return args
}

// Read calls fn for each line as it arrives. If fn returns an error, that
// ends the read and is returned. ssh is the command line to reach a host
// with, or empty to read this machine's journal.
func Read(ctx context.Context, ssh []string, target string, q Query, fn func(line string) error) error {
	quoted := q.Args()
	for i, a := range quoted {
		quoted[i] = ShellQuote(a)
	}
	remote := strings.Join(quoted, " ")
	command := []string{"sh", "-c", remote}
	if len(ssh) > 0 {
		if target == "" || strings.HasPrefix(target, "-") {
			return fmt.Errorf("invalid ssh destination %q", target)
		}
		command = append(slices.Clone(ssh), "--", target, remote)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Killing ssh does not end the read while a child of it holds the pipe.
	defer context.AfterFunc(ctx, func() { stdout.Close() })()
	readErr := load.ScanLines(stdout, fn)
	ctxErr := ctx.Err()
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	switch {
	case ctxErr != nil:
		return ctxErr
	case readErr != nil:
		return readErr
	case waitErr != nil:
		return errors.New(cmp.Or(strings.TrimSpace(stderr.String()), waitErr.Error()))
	}
	return nil
}

// ShellQuote quotes s for a POSIX shell, leaving plain words as they are.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@+,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
