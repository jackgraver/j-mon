package protocol

import (
	"os"
	"testing"
)

// The agent's containers and units carry a service.name, which is otherwise
// what marks a resource as an app.
func TestSplitKeepsAgentServicesOnTheHost(t *testing.T) {
	raw, err := os.ReadFile("testdata/agent-sample.json")
	if err != nil {
		t.Fatal(err)
	}
	req, err := ParseRequest(raw, "application/json")
	if err != nil {
		t.Fatal(err)
	}
	host, apps, rejected := Split(req)
	if len(apps) != 0 || len(host.ResourceMetrics) != len(req.ResourceMetrics) {
		t.Errorf("host got %d of %d resources, apps got %d", len(host.ResourceMetrics), len(req.ResourceMetrics), len(apps))
	}
	if rejected.Any() {
		t.Errorf("rejected %s", rejected.String())
	}
}
