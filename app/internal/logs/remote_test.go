package logs

import (
	"reflect"
	"testing"
)

func TestRemoteArgs(t *testing.T) {
	got := remoteArgs("-1h", []string{"backend", "caddy"}, true)
	want := []string{"j-mon-agent", "logs", "--since", "-1h", "--source", "backend", "--source", "caddy", "--follow"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("remoteArgs = %q", got)
	}
	if got := remoteArgs("", nil, false); !reflect.DeepEqual(got, []string{"j-mon-agent", "logs"}) {
		t.Errorf("bare = %q", got)
	}
}
