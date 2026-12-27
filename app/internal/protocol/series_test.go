package protocol

import (
	"math"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

var seriesNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func resource(scope string, attrs []*commonpb.KeyValue, metrics ...*metricspb.Metric) *metricspb.ResourceMetrics {
	return &metricspb.ResourceMetrics{
		Resource: &resourcepb.Resource{Attributes: attrs},
		ScopeMetrics: []*metricspb.ScopeMetrics{{
			Scope: &commonpb.InstrumentationScope{Name: scope}, Metrics: metrics,
		}},
	}
}

func numberPoint(v float64, labels ...*commonpb.KeyValue) *metricspb.NumberDataPoint {
	return &metricspb.NumberDataPoint{
		TimeUnixNano: uint64(seriesNow.UnixNano()), Attributes: labels,
		Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v},
	}
}

func gaugeOf(name string, points ...*metricspb.NumberDataPoint) *metricspb.Metric {
	return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: points}}}
}

func histogramOf(bounds []float64, buckets []uint64, count uint64) *metricspb.Metric {
	return &metricspb.Metric{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
		AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
		DataPoints: []*metricspb.HistogramDataPoint{{
			TimeUnixNano: uint64(seriesNow.UnixNano()), ExplicitBounds: bounds, BucketCounts: buckets, Count: count,
		}},
	}}}
}

func TestSplitNeverFilesAPointTwice(t *testing.T) {
	hostID, service := strAttr(AttrHostID, "web-01"), strAttr(AttrServiceName, "checkout")
	pid := intAttr(AttrProcessPID, 42)
	known, foreign := gaugeOf(MetricLoad1, numberPoint(1)), gaugeOf("system.gpu.utilization", numberPoint(1))
	cases := []struct {
		name                 string
		rm                   *metricspb.ResourceMetrics
		host, apps, rejected int
	}{
		{"agent", resource(ScopeName, []*commonpb.KeyValue{hostID}, known), 1, 0, 0},
		{"agent with a newer metric", resource(ScopeName, []*commonpb.KeyValue{hostID}, known, foreign), 2, 0, 0},
		{"agent with no host.id", resource(ScopeName, nil, known), 1, 0, 1},
		{"app", resource("otelhttp", []*commonpb.KeyValue{service}, foreign), 0, 1, 0},
		// SDK resource detectors add both of these to an app's resource.
		{"app with host and pid", resource("otelhttp", []*commonpb.KeyValue{service, hostID, pid}, known, foreign), 0, 2, 0},
		{"another host agent", resource("hostmetrics", []*commonpb.KeyValue{hostID}, known, foreign), 1, 1, 0},
		{"another host agent, nothing known", resource("hostmetrics", []*commonpb.KeyValue{hostID}, foreign), 0, 1, 0},
		{"another host agent's process", resource("hostmetrics", []*commonpb.KeyValue{hostID, pid}, foreign), 1, 0, 1},
		{"nameless", resource("x", nil, foreign), 1, 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, apps, rejected := Split(&Request{ResourceMetrics: []*metricspb.ResourceMetrics{tc.rm}})
			count := func(rms []*metricspb.ResourceMetrics) (n int) {
				for _, rm := range rms {
					n += pointsIn(rm, nil)
				}
				return n
			}
			if h, a, r := count(host.ResourceMetrics), count(apps), rejected.Total(); h != tc.host || a != tc.apps || r != tc.rejected {
				t.Errorf("points: host %d, apps %d, rejected %d; want %d, %d, %d", h, a, r, tc.host, tc.apps, tc.rejected)
			}
		})
	}
}

func TestDecodeSeriesMergesLabelOrder(t *testing.T) {
	a, b := strAttr("a", "1"), intAttr("b", 2)
	rm := resource("lib", []*commonpb.KeyValue{strAttr(AttrServiceName, "checkout")},
		gaugeOf("queue", numberPoint(1, a, b), numberPoint(2, b, a)))
	series, rejected := DecodeSeries([]*metricspb.ResourceMetrics{rm}, seriesNow)
	if rejected.Any() || len(series) != 1 || len(series[0].Points) != 2 {
		t.Fatalf("series = %+v, rejected %q; want one series of two points", series, rejected.String())
	}
	if series[0].Labels != `{"a":"1","b":"2"}` {
		t.Errorf("Labels = %s", series[0].Labels)
	}
}

func TestDecodeSeriesRejections(t *testing.T) {
	label := func(k, v string) *metricspb.Metric { return gaugeOf("g", numberPoint(1, strAttr(k, v))) }
	many := make([]*commonpb.KeyValue, MaxLabels+1)
	for i := range many {
		many[i] = strAttr(strings.Repeat("x", i+1), "")
	}
	late := numberPoint(1)
	late.TimeUnixNano += uint64(time.Hour)
	undated := numberPoint(1)
	undated.TimeUnixNano = 0
	cases := []struct {
		name   string
		metric *metricspb.Metric
		want   string
	}{
		{"exponential histogram", &metricspb.Metric{Name: "e", Data: &metricspb.Metric_ExponentialHistogram{
			ExponentialHistogram: &metricspb.ExponentialHistogram{DataPoints: []*metricspb.ExponentialHistogramDataPoint{{}}}}}, "exponential"},
		{"summary", &metricspb.Metric{Name: "s", Data: &metricspb.Metric_Summary{
			Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{{}}}}}, "summaries"},
		{"no temporality", &metricspb.Metric{Name: "s", Data: &metricspb.Metric_Sum{
			Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{numberPoint(1)}}}}, "temporality"},
		{"not a number", gaugeOf("g", numberPoint(math.NaN())), "finite"},
		{"no value", gaugeOf("g", &metricspb.NumberDataPoint{TimeUnixNano: 1}), "no value"},
		{"future", gaugeOf("g", late), "clock"},
		{"undated", gaugeOf("g", undated), "timestamp"},
		{"no name", gaugeOf("", numberPoint(1)), "name is empty"},
		{"too many labels", gaugeOf("g", numberPoint(1, many...)), "labels"},
		{"long label", label("k", strings.Repeat("x", MaxLabelValueLen+1)), "label value"},
		{"escape sequence", label("k", "\x1b[2J"), "control characters"},
		{"bucket mismatch", histogramOf([]float64{1, 2}, []uint64{1, 1}, 2), "bounds"},
		{"unordered bounds", histogramOf([]float64{2, 1}, []uint64{1, 1, 0}, 2), "increasing"},
		{"wrong count", histogramOf([]float64{1}, []uint64{1, 1}, 5), "add up"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rm := resource("lib", []*commonpb.KeyValue{strAttr(AttrServiceName, "checkout")},
				tc.metric, gaugeOf("good", numberPoint(1)))
			series, rejected := DecodeSeries([]*metricspb.ResourceMetrics{rm}, seriesNow)
			if len(series) != 1 || series[0].Name != "good" {
				t.Errorf("series = %+v; want only the good one", series)
			}
			if rejected.Total() != 1 || !strings.Contains(rejected.String(), tc.want) {
				t.Errorf("rejected %d, %q; want 1 mentioning %q", rejected.Total(), rejected.String(), tc.want)
			}
		})
	}
}
