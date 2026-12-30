package query

import (
	"slices"
	"testing"
)

func TestDestinations(t *testing.T) {
	known := []HostTarget{{"web", "jack@web"}, {"db", "db-alias"}, {"moved", "db"}}
	for _, tc := range []struct{ names, want []string }{
		{[]string{"web"}, []string{"jack@web"}},
		{[]string{"jack@web"}, []string{"jack@web"}},
		{[]string{"new-server"}, []string{"new-server"}},
		{[]string{"web", "jack@web", "new", "new"}, []string{"jack@web", "new"}},
		{[]string{"db"}, []string{"db"}}, // also another host's destination
	} {
		if got := Destinations(known, tc.names); !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.names, got, tc.want)
		}
	}
}
