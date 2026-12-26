package api_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"j-mon/internal/client"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

var appStart = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// appJSON is an export at a minute of an app's life: a request histogram, a
// counter, a gauge and, as extra, any further metrics.
func appJSON(minute int, extra string) string {
	ns := func(at time.Time) string { return fmt.Sprint(at.UnixNano()) }
	when := fmt.Sprintf(`"startTimeUnixNano":"%s","timeUnixNano":"%s"`, ns(appStart), ns(appStart.Add(time.Duration(minute)*time.Minute)))
	return fmt.Sprintf(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"checkout"}},
		{"key":"service.instance.id","value":{"stringValue":"a"}}]},"scopeMetrics":[{"scope":{"name":"otelhttp"},"metrics":[
		{"name":"http.server.request.duration","unit":"s","histogram":{"aggregationTemporality":2,"dataPoints":[
			{%[1]s,"count":"%[2]d","sum":%[2]d.5,"explicitBounds":[0.1,1],"bucketCounts":["%[2]d","0","0"],
			"attributes":[{"key":"http.route","value":{"stringValue":"/pay"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]}]}},
		{"name":"orders","sum":{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[{%[1]s,"asInt":"%[2]d"}]}},
		{"name":"queue","gauge":{"dataPoints":[{%[1]s,"asDouble":%[2]d}]}}%[3]s]}]}]}`, when, minute*60, extra)
}

const summaryMetric = `,{"name":"old","summary":{"dataPoints":[{"timeUnixNano":"1"},{"timeUnixNano":"2"}]}}`

func seedApp(t *testing.T, srv *httptest.Server) {
	t.Helper()
	for _, minute := range []int{1, 2, 3} {
		if code, out := post(t, srv, testToken, appJSON(minute, "")); code != http.StatusOK || strings.TrimSpace(out) != "{}" {
			t.Fatalf("post = %d %s", code, out)
		}
	}
}

func TestAppNeedsNoHost(t *testing.T) {
	srv, store := newServer(t, testToken)
	seedApp(t, srv)
	hosts, err := store.Overview(context.Background(), 1)
	if err != nil || len(hosts) != 0 {
		t.Errorf("an app appeared as a host: %+v, %v", hosts, err)
	}
	series, err := store.Series(context.Background(), query.SeriesQuery{Metric: "orders", Since: appStart})
	if err != nil || len(series) != 1 {
		t.Fatalf("Series = %+v, %v", series, err)
	}
	if rate, _ := series[0].Counter.PerSec(); rate != 1 {
		t.Errorf("rate = %v, want 1", rate)
	}
}

func TestHostMetricsMakeNoSeries(t *testing.T) {
	srv, store := newServer(t, testToken)
	body := otlp(t, fmt.Sprintf(`{"host":{"id":"web-01"},"samples":[%s]}`, sampleJSON("2026-11-14T12:00:00Z", 0)))
	if code, out := post(t, srv, testToken, body); code != http.StatusOK {
		t.Fatalf("post = %d %s", code, out)
	}
	if sources, err := store.MetricSources(context.Background()); err != nil || len(sources) != 0 {
		t.Errorf("sources = %+v, %v", sources, err)
	}
}

func TestPartialSuccessNamesWhatWasRefused(t *testing.T) {
	srv, _ := newServer(t, testToken)
	code, out := post(t, srv, testToken, appJSON(1, summaryMetric))
	if code != http.StatusOK || !strings.Contains(out, `"rejectedDataPoints":"2"`) || !strings.Contains(out, "summaries") {
		t.Errorf("JSON: %d %s", code, out)
	}

	req, err := protocol.ParseRequest([]byte(appJSON(2, summaryMetric)), "application/json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	code, out = postRaw(t, srv, raw, map[string]string{"Content-Type": "application/x-protobuf"})
	_, _, tagLen := protowire.ConsumeTag([]byte(out))
	if code != http.StatusOK || tagLen <= 0 {
		t.Fatalf("protobuf: %d %q", code, out)
	}
	partial, _ := protowire.ConsumeBytes([]byte(out)[tagLen:])
	_, _, tagLen = protowire.ConsumeTag(partial)
	if n, _ := protowire.ConsumeVarint(partial[tagLen:]); n != 2 || !strings.Contains(string(partial), "summaries") {
		t.Errorf("protobuf: %d refused, %q", n, partial)
	}
}

func TestSeriesEndpointChecksItsParameters(t *testing.T) {
	srv, _ := newServer(t, testToken)
	for path, want := range map[string]int{
		"/v1/series?metric=x&since=0": http.StatusOK,
		"/v1/series?since=0":          http.StatusBadRequest,
		"/v1/series?metric=x":         http.StatusBadRequest,
	} {
		if code, out := get(t, srv, testToken, path); code != want {
			t.Errorf("%s = %d %s, want %d", path, code, out, want)
		}
	}
	if code, _ := get(t, srv, "", "/v1/sources"); code != http.StatusUnauthorized {
		t.Errorf("sources without a token = %d", code)
	}
}

// TestClientMatchesStorageForApps extends TestClientMatchesStorage's
// contract to app metrics.
func TestClientMatchesStorageForApps(t *testing.T) {
	srv, store := newServer(t, testToken)
	seedApp(t, srv)
	remote, err := client.New(srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reads := map[string]func(query.Source) (any, error){
		"MetricSources": func(s query.Source) (any, error) { return s.MetricSources(ctx) },
	}
	for _, metric := range []string{"http.server.request.duration", "orders", "queue", "absent"} {
		reads["Series "+metric] = func(s query.Source) (any, error) {
			return s.Series(ctx, query.SeriesQuery{Metric: metric, Source: "checkout", Since: appStart})
		}
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			local, err := read(store)
			if err != nil {
				t.Fatal(err)
			}
			over, err := read(remote)
			if err != nil {
				t.Fatal(err)
			}
			if a, b := mustJSON(t, local), mustJSON(t, over); !bytes.Equal(a, b) {
				t.Errorf("local and remote disagree:\n local: %s\nremote: %s", a, b)
			}
		})
	}
}
