package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// Resource attributes that identify what sent an app metric.
const (
	AttrServiceName      = "service.name"
	AttrServiceNamespace = "service.namespace"
	AttrServiceInstance  = "service.instance.id"
)

// Limits on one series. A point over any of them is rejected rather than
// cut to fit, since cutting could merge two series into one.
const (
	MaxLabels          = 32
	MaxLabelNameLen    = 128
	MaxLabelValueLen   = 256
	MaxMetricNameLen   = 255
	MaxUnitLen         = 63
	MaxSourceFieldLen  = 256
	MaxHistogramBounds = 256
)

// Kind is how a series' points are to be read.
type Kind string

const (
	KindGauge     Kind = "gauge"
	KindSum       Kind = "sum"
	KindHistogram Kind = "histogram"
)

// Temporality says whether a sum or histogram point counts from its
// stream's start (cumulative) or from the previous point (delta).
type Temporality string

const (
	Cumulative Temporality = "cumulative"
	Delta      Temporality = "delta"
)

// SourceID identifies what a series came from. Service is empty for a
// metric reported about a host rather than by an app.
type SourceID struct {
	Service   string `json:"service,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Instance  string `json:"instance,omitempty"`
	Host      string `json:"host,omitempty"`
}

// SeriesKey is a series' whole identity. Unlike a Series it is comparable,
// so Labels and Bounds are held as canonical JSON.
type SeriesKey struct {
	Source      SourceID
	Name        string
	Scope       string
	Unit        string
	Kind        Kind
	Temporality Temporality
	Monotonic   bool
	Labels      string
	Bounds      string
}

// Series is one stream of points from an app.
type Series struct {
	SeriesKey
	Points []Point
}

// Point is one reading. Count and Buckets are set only for a histogram,
// whose Value is the sum of what it observed.
type Point struct {
	At time.Time
	// Start is when the count began, or zero if the sender didn't say.
	Start time.Time
	// Value is nil for a histogram that carried no sum.
	Value   *float64
	Count   uint64
	Buckets []uint64
}

// Rejections counts refused data points by reason, for partialSuccess.
type Rejections struct {
	reasons []string
	points  map[string]int
}

// Add records n points refused for reason.
func (r *Rejections) Add(reason string, n int) {
	if r.points == nil {
		r.points = map[string]int{}
	}
	if _, seen := r.points[reason]; !seen {
		r.reasons = append(r.reasons, reason)
	}
	r.points[reason] += n
}

// Merge adds every rejection in o.
func (r *Rejections) Merge(o Rejections) {
	for _, reason := range o.reasons {
		r.Add(reason, o.points[reason])
	}
}

// Any reports whether anything was refused.
func (r *Rejections) Any() bool { return len(r.reasons) > 0 }

// Total is how many points were refused.
func (r *Rejections) Total() int {
	n := 0
	for _, p := range r.points {
		n += p
	}
	return n
}

// String lists the reasons with their counts.
func (r *Rejections) String() string {
	parts := make([]string, len(r.reasons))
	for i, reason := range r.reasons {
		noun := "data points"
		if r.points[reason] == 1 {
			noun = "data point"
		}
		parts[i] = fmt.Sprintf("%d %s: %s", r.points[reason], noun, reason)
	}
	return strings.Join(parts, "; ")
}

// hostMetrics are the names Decode files in the host tables.
var hostMetrics = map[string]bool{
	MetricCPUTime: true, MetricCPUCount: true, MetricLoad1: true, MetricLoad5: true, MetricLoad15: true,
	MetricUptime: true, MetricMemLimit: true, MetricMemUsage: true, MetricMemAvailable: true,
	MetricPagingUsage: true, MetricFSUsage: true, MetricFSInodes: true,
	MetricNetIO: true, MetricNetPackets: true, MetricNetErrors: true, MetricNetDropped: true,
	MetricRunQueue: true, MetricProcessCount: true, MetricThreadCount: true,
	MetricProcCPU: true, MetricProcMemory: true, MetricProcVirtual: true, MetricProcThreads: true, MetricProcDiskIO: true,
}

// Split divides a request between Decode and DecodeSeries, so that no point
// is stored twice. Resources neither can use go to Decode, which skips them,
// and are counted in rejected.
//
// Anything j-mon-agent sent is host data. Otherwise service.name decides:
// OpenTelemetry SDKs always set it, often beside a host.id or process.pid
// that would make an app look like a host. What is left describes a host,
// and only the metrics the host tables have no column for become series.
func Split(req *Request) (host *Request, apps []*metricspb.ResourceMetrics, rejected Rejections) {
	host = &Request{}
	for _, rm := range req.GetResourceMetrics() {
		attrs := attrsOf(rm.GetResource().GetAttributes())
		_, isProcess := attrs[AttrProcessPID]
		_, hasPID := attrs.int(AttrProcessPID)
		agent := fromAgent(rm)
		switch {
		case attrs.str(AttrServiceName) != "" && !agent:
			apps = append(apps, rm)
		case attrs.str(AttrHostID) == "":
			rejected.Add("their resource has no host.id or service.name", pointsIn(rm, nil))
			host.ResourceMetrics = append(host.ResourceMetrics, rm)
		case isProcess && !hasPID:
			rejected.Add("their resource's process.pid is not an integer", pointsIn(rm, nil))
			host.ResourceMetrics = append(host.ResourceMetrics, rm)
		case agent:
			host.ResourceMetrics = append(host.ResourceMetrics, rm)
		case isProcess:
			if n := pointsIn(rm, isForeign); n > 0 {
				rejected.Add("process metrics j-mon has no column for are not stored", n)
			}
			host.ResourceMetrics = append(host.ResourceMetrics, rm)
		default:
			known, foreign := splitMetrics(rm)
			if known != nil {
				host.ResourceMetrics = append(host.ResourceMetrics, known)
			}
			if foreign != nil {
				apps = append(apps, foreign)
			}
		}
	}
	return host, apps, rejected
}

func isForeign(m *metricspb.Metric) bool { return !hostMetrics[m.GetName()] }

func fromAgent(rm *metricspb.ResourceMetrics) bool {
	return slices.ContainsFunc(rm.GetScopeMetrics(), func(sm *metricspb.ScopeMetrics) bool {
		return sm.GetScope().GetName() == ScopeName
	})
}

// splitMetrics leaves known nil only when there were foreign metrics and
// nothing else: a resource with no metrics at all stays with the host path,
// which refuses it.
func splitMetrics(rm *metricspb.ResourceMetrics) (known, foreign *metricspb.ResourceMetrics) {
	part := func(keep func(*metricspb.Metric) bool) *metricspb.ResourceMetrics {
		out := &metricspb.ResourceMetrics{Resource: rm.GetResource()}
		for _, sm := range rm.GetScopeMetrics() {
			var metrics []*metricspb.Metric
			for _, m := range sm.GetMetrics() {
				if keep(m) {
					metrics = append(metrics, m)
				}
			}
			if len(metrics) > 0 {
				out.ScopeMetrics = append(out.ScopeMetrics, &metricspb.ScopeMetrics{Scope: sm.GetScope(), Metrics: metrics})
			}
		}
		return out
	}
	foreign = part(isForeign)
	if len(foreign.ScopeMetrics) == 0 {
		return rm, nil
	}
	known = part(func(m *metricspb.Metric) bool { return !isForeign(m) })
	if len(known.ScopeMetrics) == 0 {
		known = nil
	}
	return known, foreign
}

// pointsIn counts a resource's data points, in the metrics match accepts or
// in all of them if it is nil.
func pointsIn(rm *metricspb.ResourceMetrics, match func(*metricspb.Metric) bool) int {
	n := 0
	for _, sm := range rm.GetScopeMetrics() {
		for _, m := range sm.GetMetrics() {
			if match == nil || match(m) {
				n += pointCount(m)
			}
		}
	}
	return n
}

func pointCount(m *metricspb.Metric) int {
	return len(m.GetGauge().GetDataPoints()) + len(m.GetSum().GetDataPoints()) +
		len(m.GetHistogram().GetDataPoints()) + len(m.GetExponentialHistogram().GetDataPoints()) +
		len(m.GetSummary().GetDataPoints())
}

// DecodeSeries turns app resources into series. Unlike host samples, points
// are judged one at a time: a request can carry many apps, relayed by an
// OpenTelemetry Collector, and one bad point is no reason to lose the rest.
// Points stamped after horizon are refused.
func DecodeSeries(apps []*metricspb.ResourceMetrics, horizon time.Time) ([]Series, Rejections) {
	d := seriesDecoder{index: map[SeriesKey]int{}, horizon: horizon}
	for _, rm := range apps {
		source, err := sourceOf(rm.GetResource())
		if err != nil {
			d.rejected.Add(err.Error(), pointsIn(rm, nil))
			continue
		}
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				d.metric(SeriesKey{
					Source: source,
					Scope:  sm.GetScope().GetName(),
					Name:   m.GetName(),
					Unit:   m.GetUnit(),
				}, m)
			}
		}
	}
	return d.series, d.rejected
}

type seriesDecoder struct {
	series   []Series
	index    map[SeriesKey]int
	rejected Rejections
	horizon  time.Time
}

func sourceOf(r *resourcepb.Resource) (SourceID, error) {
	attrs := attrsOf(r.GetAttributes())
	id := SourceID{
		Service:   attrs.str(AttrServiceName),
		Namespace: attrs.str(AttrServiceNamespace),
		Instance:  attrs.str(AttrServiceInstance),
		Host:      attrs.str(AttrHostID),
	}
	if id.Host == "" {
		id.Host = attrs.str(AttrHostName)
	}
	for _, f := range []struct{ name, value string }{
		{AttrServiceName, id.Service}, {AttrServiceNamespace, id.Namespace},
		{AttrServiceInstance, id.Instance}, {AttrHostID, id.Host},
	} {
		if err := checkText(f.name, f.value, MaxSourceFieldLen); err != nil {
			return id, err
		}
	}
	return id, nil
}

func checkText(what, s string, limit int) error {
	if len(s) > limit {
		return fmt.Errorf("%s is over %d bytes", what, limit)
	}
	if hasControlChars(s) {
		return fmt.Errorf("%s contains control characters", what)
	}
	return nil
}

func (d *seriesDecoder) metric(key SeriesKey, m *metricspb.Metric) {
	if err := checkMetric(key); err != nil {
		d.rejected.Add(err.Error(), pointCount(m))
		return
	}
	switch data := m.GetData().(type) {
	case *metricspb.Metric_Gauge:
		key.Kind = KindGauge
		d.numbers(key, data.Gauge.GetDataPoints())
	case *metricspb.Metric_Sum:
		key.Kind = KindSum
		key.Monotonic = data.Sum.GetIsMonotonic()
		if key.Temporality = temporalityOf(data.Sum.GetAggregationTemporality()); key.Temporality == "" {
			d.rejected.Add("their sum or histogram has no aggregation temporality", pointCount(m))
			return
		}
		d.numbers(key, data.Sum.GetDataPoints())
	case *metricspb.Metric_Histogram:
		key.Kind = KindHistogram
		key.Monotonic = true
		if key.Temporality = temporalityOf(data.Histogram.GetAggregationTemporality()); key.Temporality == "" {
			d.rejected.Add("their sum or histogram has no aggregation temporality", pointCount(m))
			return
		}
		d.histograms(key, data.Histogram.GetDataPoints())
	case *metricspb.Metric_ExponentialHistogram:
		d.rejected.Add("exponential histograms are not supported; use explicit-bucket histograms", pointCount(m))
	case *metricspb.Metric_Summary:
		d.rejected.Add("summaries are not supported; use explicit-bucket histograms", pointCount(m))
	}
}

func checkMetric(key SeriesKey) error {
	if key.Name == "" {
		return fmt.Errorf("metric name is empty")
	}
	if err := checkText("metric name", key.Name, MaxMetricNameLen); err != nil {
		return err
	}
	if err := checkText("unit", key.Unit, MaxUnitLen); err != nil {
		return err
	}
	return checkText("scope name", key.Scope, MaxSourceFieldLen)
}

func temporalityOf(t metricspb.AggregationTemporality) Temporality {
	switch t {
	case metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE:
		return Cumulative
	case metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA:
		return Delta
	}
	return ""
}

func (d *seriesDecoder) numbers(key SeriesKey, points []*metricspb.NumberDataPoint) {
	for _, p := range points {
		if noValue(p.GetFlags()) {
			continue
		}
		v := number(p)
		switch {
		case p.GetValue() == nil:
			d.rejected.Add("no value", 1)
			continue
		case !finite(v):
			d.rejected.Add("value is not a finite number", 1)
			continue
		}
		d.point(key, p.GetAttributes(), p.GetTimeUnixNano(), p.GetStartTimeUnixNano(), Point{Value: &v})
	}
}

func (d *seriesDecoder) histograms(key SeriesKey, points []*metricspb.HistogramDataPoint) {
	for _, p := range points {
		if noValue(p.GetFlags()) {
			continue
		}
		if err := checkHistogram(p); err != nil {
			d.rejected.Add(err.Error(), 1)
			continue
		}
		pointKey := key
		pointKey.Bounds = canonicalBounds(p.GetExplicitBounds())
		d.point(pointKey, p.GetAttributes(), p.GetTimeUnixNano(), p.GetStartTimeUnixNano(),
			Point{Value: p.Sum, Count: p.GetCount(), Buckets: p.GetBucketCounts()})
	}
}

// noValue recognises OTLP's marker for "this series has stopped", which has
// no reading to store or to refuse.
func noValue(flags uint32) bool {
	return flags&uint32(metricspb.DataPointFlags_DATA_POINT_FLAGS_NO_RECORDED_VALUE_MASK) != 0
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func checkHistogram(p *metricspb.HistogramDataPoint) error {
	bounds, buckets := p.GetExplicitBounds(), p.GetBucketCounts()
	if len(bounds) > MaxHistogramBounds {
		return fmt.Errorf("histogram has over %d bucket bounds", MaxHistogramBounds)
	}
	if len(buckets) != len(bounds)+1 && len(buckets)+len(bounds) > 0 {
		return fmt.Errorf("histogram's bucket counts don't match its bounds")
	}
	for i, b := range bounds {
		if !finite(b) || i > 0 && b <= bounds[i-1] {
			return fmt.Errorf("histogram's bounds are not increasing")
		}
	}
	if p.Sum != nil && !finite(p.GetSum()) {
		return fmt.Errorf("value is not a finite number")
	}
	var total uint64
	for _, n := range buckets {
		if n > math.MaxInt64-total {
			return fmt.Errorf("histogram's count is out of range")
		}
		total += n
	}
	if len(buckets) > 0 && total != p.GetCount() || p.GetCount() > math.MaxInt64 {
		return fmt.Errorf("histogram's bucket counts don't add up to its count")
	}
	return nil
}

func (d *seriesDecoder) point(key SeriesKey, labels []*commonpb.KeyValue, at, start uint64, p Point) {
	if at == 0 {
		d.rejected.Add("no timestamp", 1)
		return
	}
	if at > math.MaxInt64 || time.Unix(0, int64(at)).After(d.horizon) {
		d.rejected.Add("timestamp is too far in the future; check the sender's clock", 1)
		return
	}
	p.At = time.Unix(0, int64(at)).UTC()
	if start > 0 && start <= at {
		p.Start = time.Unix(0, int64(start)).UTC()
	}
	var err error
	if key.Labels, err = canonicalLabels(labels); err != nil {
		d.rejected.Add(err.Error(), 1)
		return
	}
	i, ok := d.index[key]
	if !ok {
		i = len(d.series)
		d.index[key] = i
		d.series = append(d.series, Series{SeriesKey: key})
	}
	d.series[i].Points = append(d.series[i].Points, p)
}

// canonicalLabels renders attributes as a JSON object of strings with sorted
// keys, so one label set always makes one series whatever order it is sent in.
func canonicalLabels(kvs []*commonpb.KeyValue) (string, error) {
	if len(kvs) > MaxLabels {
		return "", fmt.Errorf("over %d labels", MaxLabels)
	}
	labels := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		value := labelValue(kv.GetValue())
		if err := checkText("a label name", kv.GetKey(), MaxLabelNameLen); err != nil {
			return "", err
		}
		if err := checkText("a label value", value, MaxLabelValueLen); err != nil {
			return "", err
		}
		labels[kv.GetKey()] = value
	}
	raw, err := json.Marshal(labels)
	return string(raw), err
}

func labelValue(v *commonpb.AnyValue) string {
	switch v := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return v.StringValue
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(v.BoolValue)
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(v.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(v.DoubleValue, 'g', -1, 64)
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(v.BytesValue)
	case *commonpb.AnyValue_ArrayValue:
		parts := make([]string, len(v.ArrayValue.GetValues()))
		for i, item := range v.ArrayValue.GetValues() {
			parts[i] = strconv.Quote(labelValue(item))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case *commonpb.AnyValue_KvlistValue:
		parts := make([]string, len(v.KvlistValue.GetValues()))
		for i, kv := range v.KvlistValue.GetValues() {
			parts[i] = strconv.Quote(kv.GetKey()) + ":" + strconv.Quote(labelValue(kv.GetValue()))
		}
		slices.Sort(parts)
		return "{" + strings.Join(parts, ",") + "}"
	}
	return ""
}

func canonicalBounds(bounds []float64) string {
	if len(bounds) == 0 {
		return ""
	}
	parts := make([]string, len(bounds))
	for i, b := range bounds {
		parts[i] = strconv.FormatFloat(b, 'g', -1, 64)
	}
	return "[" + strings.Join(parts, ",") + "]"
}
