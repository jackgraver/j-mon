package protocol

import (
	"bytes"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func goldenFrame(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/agent-sample.json")
	if err != nil {
		t.Fatal(err)
	}
	return `{"cursor":7,"metrics":` + strings.TrimSpace(string(raw)) + `}`
}

// compare reads line both ways. The agent's reader may refuse it, but if it
// does not, protojson must accept it too and give the same reports.
func compare(t *testing.T, line string) (fast bool) {
	t.Helper()
	got, req, err := ParseAgentFrame([]byte(line))
	if err != nil {
		return false
	}
	var want PullFrame
	if err := json.Unmarshal([]byte(line), &want); err != nil {
		t.Fatalf("read a frame that is not one: %v\n%s", err, line)
	}
	wantReq, err := ParseRequest(want.Metrics, "application/json")
	if err != nil {
		t.Fatalf("read a frame protojson refuses: %v\n%s", err, line)
	}
	if got.Cursor != want.Cursor || got.CaughtUp != want.CaughtUp {
		t.Fatalf("frame = %+v, want %+v", got, want)
	}
	reports, dropped := Decode(req)
	wantReports, wantDropped := Decode(wantReq)
	if dropped != wantDropped || !reflect.DeepEqual(reports, wantReports) {
		t.Fatalf("dropped %d, protojson %d\n%+v\nprotojson\n%+v\n%s", dropped, wantDropped, reports, wantReports, line)
	}
	return true
}

func TestAgentFrameReadsTheGoldenSample(t *testing.T) {
	if !compare(t, goldenFrame(t)) {
		t.Fatal("the agent's own output needed protojson")
	}
}

func TestAgentFrameTakesOrRefuses(t *testing.T) {
	const (
		attrs = `"attributes":[{"key":"host.id","value":{"stringValue":"h"}}]`
		point = `"timeUnixNano":"1798346513981000000","asInt":"5"`
	)
	frame := func(attrs, metric string) string {
		return `{"cursor":1,"metrics":{"resourceMetrics":[{"resource":{` + attrs + `},"scopeMetrics":[{"metrics":[` + metric + `]}]}]}}`
	}
	sum := func(point string) string {
		return frame(attrs, `{"name":"system.memory.limit","sum":{"dataPoints":[{`+point+`}]}}`)
	}
	for name, c := range map[string]struct {
		line string
		fast bool
	}{
		"int as string":        {sum(point), true},
		"ints as numbers":      {sum(`"timeUnixNano":1798346513981000000,"asInt":5`), true},
		"negative int":         {sum(`"timeUnixNano":"1","asInt":"-5"`), true},
		"largest ints":         {sum(`"timeUnixNano":"18446744073709551615","asInt":"9223372036854775807"`), true},
		"double as string":     {sum(`"timeUnixNano":"1","asDouble":"1.5e3"`), true},
		"null start":           {sum(point + `,"startTimeUnixNano":null`), true},
		"null other value":     {sum(point + `,"asDouble":null`), true},
		"time zero":            {sum(`"timeUnixNano":"0","asInt":"5"`), true},
		"unknown field":        {sum(point + `,"later":{"a":[1]}`), true},
		"unknown metric":       {frame(attrs, `{"name":"new","gauge":{"dataPoints":[{`+point+`}]}}`), true},
		"escaped text":         {frame(strings.Replace(attrs, `"h"`, `"h\u00e9\n"`, 1), `{"name":"new","gauge":{"dataPoints":[{`+point+`}]}}`), true},
		"no host":              {frame(strings.Replace(attrs, "host.id", "other", 1), `{"name":"new","gauge":{"dataPoints":[{`+point+`}]}}`), true},
		"int with exponent":    {sum(`"timeUnixNano":"1","asInt":1e3`), false},
		"int with fraction":    {sum(`"timeUnixNano":"1","asInt":"5.0"`), false},
		"int too large":        {sum(`"timeUnixNano":"1","asInt":"9223372036854775808"`), false},
		"empty int":            {sum(`"timeUnixNano":"1","asInt":""`), false},
		"padded int":           {sum(`"timeUnixNano":"1","asInt":" 5"`), false},
		"double NaN":           {sum(`"timeUnixNano":"1","asDouble":"NaN"`), false},
		"double too large":     {sum(`"timeUnixNano":"1","asDouble":1e400`), false},
		"wrong type":           {sum(`"timeUnixNano":"1","asInt":true`), false},
		"no value":             {sum(`"timeUnixNano":"1"`), false},
		"two values":           {sum(point + `,"asDouble":1`), false},
		"no time":              {sum(`"asInt":"5"`), false},
		"null point":           {frame(attrs, `{"name":"a","sum":{"dataPoints":[null]}}`), false},
		"proto field names":    {sum(`"time_unix_nano":"1","as_int":"5"`), false},
		"proto name for start": {sum(point + `,"start_time_unix_nano":"1"`), false},
		"histogram":            {frame(attrs, `{"name":"a","histogram":{"dataPoints":[{"timeUnixNano":"1","count":"1"}]}}`), false},
		"sum and gauge":        {frame(attrs, `{"name":"a","sum":{"dataPoints":[{`+point+`}]},"gauge":{"dataPoints":[{`+point+`}]}}`), false},
		"null metric":          {frame(attrs, `null`), false},
		"boolean attribute":    {frame(strings.Replace(attrs, `"stringValue":"h"`, `"boolValue":true`, 1), `{"name":"a","sum":{"dataPoints":[{`+point+`}]}}`), false},
		"lone surrogate":       {frame(strings.Replace(attrs, `"h"`, `"\ud800"`, 1), `{"name":"a","sum":{"dataPoints":[{`+point+`}]}}`), false},
		"invalid UTF-8":        {frame(strings.Replace(attrs, `"h"`, "\"\xff\"", 1), `{"name":"a","sum":{"dataPoints":[{`+point+`}]}}`), false},
		"null metrics":         {`{"cursor":1,"metrics":null}`, false},
		"no resources":         {`{"cursor":1,"metrics":{"resourceMetrics":[]}}`, false},
		"caught up":            {`{"caught_up":true}`, false},
		"trailing text":        {sum(point) + "x", false},
	} {
		t.Run(name, func(t *testing.T) {
			if fast := compare(t, c.line); fast != c.fast {
				t.Errorf("fast = %v, want %v", fast, c.fast)
			}
		})
	}
}

// TestAgentFrameMatchesProtojson damages the golden sample at random.
func TestAgentFrameMatchesProtojson(t *testing.T) {
	golden := goldenFrame(t)
	fast := 0
	const seeds = 1000
	for seed := range uint64(seeds) {
		dec := json.NewDecoder(strings.NewReader(golden))
		dec.UseNumber()
		var tree map[string]any
		if err := dec.Decode(&tree); err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewPCG(seed, 1))
		var spots []func()
		findSpots(rng, tree["metrics"], &spots)
		for range 1 + rng.IntN(4) {
			spots[rng.IntN(len(spots))]()
		}
		var line bytes.Buffer
		if err := json.NewEncoder(&line).Encode(tree); err != nil {
			t.Fatal(err)
		}
		if compare(t, line.String()) {
			fast++
		}
	}
	if fast < seeds/10 || fast > seeds*9/10 {
		t.Errorf("%d of %d frames were read without protojson; the damage tests only one side", fast, seeds)
	}
}

// findSpots collects a change to make at each field under v that Decode reads.
func findSpots(rng *rand.Rand, v any, spots *[]func()) {
	switch v := v.(type) {
	case []any:
		for i := range v {
			findSpots(rng, v[i], spots)
			*spots = append(*spots, func() { v[i] = pick[any](rng, nil, map[string]any{}, json.Number("1"), v[rng.IntN(len(v))]) })
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			switch k {
			case "unit", "aggregationTemporality", "isMonotonic":
				continue
			}
			findSpots(rng, v[k], spots)
			*spots = append(*spots, func() { damage(rng, v, k) })
		}
	}
}

func damage(rng *rand.Rand, m map[string]any, k string) {
	old := m[k]
	switch rng.IntN(6) {
	case 0:
		delete(m, k)
	case 1:
		m[k] = nil
	case 2:
		m["unknown"] = map[string]any{"a": []any{true, nil}}
	case 3:
		delete(m, k)
		m[strings.NewReplacer("U", "_u", "N", "_n", "M", "_m", "P", "_p", "V", "_v", "D", "_d", "I", "_i", "T", "_t").Replace(k)] = old
	case 4:
		m[k] = pick[any](rng, "", "5", "-5", "5.0", "5e2", " 5", "05", "NaN", "Infinity", "x", true,
			json.Number("5"), json.Number("-5"), json.Number("5.5"), json.Number("5e2"), json.Number("-0"),
			json.Number("18446744073709551615"), []any{}, map[string]any{})
	case 5:
		other := pick(rng, "asInt", "asDouble", "stringValue", "intValue", "gauge", "sum", "startTimeUnixNano")
		if _, taken := m[other]; !taken {
			m[other] = old
		}
	}
}

func pick[T any](rng *rand.Rand, from ...T) T { return from[rng.IntN(len(from))] }
