package startup

import (
	"context"
	"fmt"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/config"
)

const hideDetails = `With no rule, lists the ones there are. A rule is a service's name as the views
show it, and may use * and ?, quoted from the shell:

    j-mon hide do-agent droplet-agent
    j-mon hide 'backup-*'

Hidden services are left out of the metrics commands, and logs treats their
lines like the operating system's own. They are still collected: -all shows
them, as -system does in logs, and unhide brings them back with their history.`

func hide(_ context.Context, c *jcli.Call, _ *struct{}) error {
	if len(c.Args) > 0 {
		return config.AddHide(c.Args...)
	}
	rules, err := config.LoadHide()
	if err != nil {
		return err
	}
	for _, rule := range rules {
		fmt.Fprintln(c.Stdout, rule)
	}
	if len(rules) == 0 {
		fmt.Fprintln(c.Stderr, "Nothing is hidden.")
	}
	return nil
}

func unhide(_ context.Context, c *jcli.Call, _ *struct{}) error {
	return config.RemoveHide(c.Args...)
}

// hides is the test for services to leave out, other than those named.
func (o *hideOpts) hides(named ...string) (func(string) bool, error) {
	if o.All {
		return func(string) bool { return false }, nil
	}
	rules, err := config.LoadHide()
	return rules.Except(named...), err
}
