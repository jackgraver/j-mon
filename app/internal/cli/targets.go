package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"j-mon/internal/query"
	"j-mon/internal/view"
)

// TargetProblems prints a line for each agent the collector behind src is
// having trouble pulling, and nothing if all is well.
func TargetProblems(ctx context.Context, src query.Source, out io.Writer) error {
	targets, err := src.Targets(ctx)
	if err != nil {
		return err
	}
	problems := view.TargetProblems(targets, time.Now())
	if len(problems) > 0 {
		fmt.Fprintln(out)
	}
	for _, line := range problems {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}

// TargetSummary is TargetProblems as one line, for Watch's header.
func TargetSummary(ctx context.Context, src query.Source) string {
	targets, err := src.Targets(ctx)
	if err != nil {
		return "collector: " + oneLine(err.Error())
	}
	return view.TargetSummary(targets, time.Now())
}
