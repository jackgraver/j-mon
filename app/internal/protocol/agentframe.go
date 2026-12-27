package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// The structs below are the part of a pull frame that j-mon-agent writes and
// Decode reads. json.Number takes a number whether or not it is quoted, as
// OTLP/JSON allows, and is empty when the field is missing or null.

type agentFrame struct {
	Cursor   uint64 `json:"cursor"`
	CaughtUp bool   `json:"caught_up"`
	Metrics  struct {
		ResourceMetrics []agentResource `json:"resourceMetrics"`
	} `json:"metrics"`
}

type agentResource struct {
	Resource struct {
		Attributes []agentAttr `json:"attributes"`
	} `json:"resource"`
	ScopeMetrics []struct {
		Scope struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"scope"`
		Metrics []agentMetric `json:"metrics"`
	} `json:"scopeMetrics"`
}

type agentMetric struct {
	Name  string       `json:"name"`
	Sum   *agentPoints `json:"sum"`
	Gauge *agentPoints `json:"gauge"`
}

type agentPoints struct {
	DataPoints []agentPoint `json:"dataPoints"`
}

type agentPoint struct {
	Attributes []agentAttr `json:"attributes"`
	Start      json.Number `json:"startTimeUnixNano"`
	Time       json.Number `json:"timeUnixNano"`
	Double     json.Number `json:"asDouble"`
	Int        json.Number `json:"asInt"`

	// protojson takes the proto spelling of every field. For the others that
	// leaves something required missing, which is noticed anyway.
	ProtoStart json.Number `json:"start_time_unix_nano"`
}

type agentAttr struct {
	Key   string `json:"key"`
	Value struct {
		String *string     `json:"stringValue"`
		Int    json.Number `json:"intValue"`
	} `json:"value"`
}

// ParseAgentFrame reads a data frame about three times faster than
// unmarshalling a PullFrame and passing its Metrics to ParseRequest, which is
// what to do with a line it returns an error for.
//
// It refuses whatever it could read differently: a missing or empty field
// that the agent always sends, a value or metric of a kind the agent does not
// use, and text that is not valid Unicode. Other fields are ignored unchecked,
// so it keeps a frame that protojson would refuse only because of one of them.
func ParseAgentFrame(line []byte) (PullFrame, *Request, error) {
	fail := func(err error) (PullFrame, *Request, error) { return PullFrame{}, nil, err }

	// encoding/json replaces bad UTF-8 and lone surrogates; protojson refuses
	// them. Any escaped surrogate will do, as the agent escapes none.
	if !utf8.Valid(line) || bytes.Contains(line, []byte(`\ud`)) || bytes.Contains(line, []byte(`\uD`)) {
		return fail(errors.New("text that may not be valid Unicode"))
	}
	var f agentFrame
	if err := json.Unmarshal(line, &f); err != nil {
		return fail(err)
	}
	if len(f.Metrics.ResourceMetrics) == 0 {
		return fail(errors.New("no resourceMetrics"))
	}
	req := &Request{ResourceMetrics: make([]*metricspb.ResourceMetrics, len(f.Metrics.ResourceMetrics))}
	for i := range f.Metrics.ResourceMetrics {
		rm, err := f.Metrics.ResourceMetrics[i].proto()
		if err != nil {
			return fail(fmt.Errorf("resource %d: %w", i, err))
		}
		req.ResourceMetrics[i] = rm
	}
	return PullFrame{Cursor: f.Cursor, CaughtUp: f.CaughtUp}, req, nil
}

func (r *agentResource) proto() (*metricspb.ResourceMetrics, error) {
	if len(r.Resource.Attributes) == 0 || len(r.ScopeMetrics) == 0 {
		return nil, errors.New("no attributes or no scopeMetrics")
	}
	attrs, err := protoAttrs(r.Resource.Attributes)
	if err != nil {
		return nil, err
	}
	out := &metricspb.ResourceMetrics{Resource: &resourcepb.Resource{Attributes: attrs}}
	for i := range r.ScopeMetrics {
		s := &r.ScopeMetrics[i]
		if len(s.Metrics) == 0 {
			return nil, errors.New("a scope with no metrics")
		}
		sm := &metricspb.ScopeMetrics{
			Scope:   &commonpb.InstrumentationScope{Name: s.Scope.Name, Version: s.Scope.Version},
			Metrics: make([]*metricspb.Metric, len(s.Metrics)),
		}
		for j := range s.Metrics {
			if sm.Metrics[j], err = s.Metrics[j].proto(); err != nil {
				return nil, fmt.Errorf("metric %q: %w", s.Metrics[j].Name, err)
			}
		}
		out.ScopeMetrics = append(out.ScopeMetrics, sm)
	}
	return out, nil
}

func (m *agentMetric) proto() (*metricspb.Metric, error) {
	if m.Name == "" || (m.Sum == nil) == (m.Gauge == nil) {
		return nil, errors.New("no name, or not one of sum and gauge")
	}
	data := m.Sum
	if data == nil {
		data = m.Gauge
	}
	if len(data.DataPoints) == 0 {
		return nil, errors.New("no dataPoints")
	}
	points := make([]*metricspb.NumberDataPoint, len(data.DataPoints))
	for i := range data.DataPoints {
		p, err := data.DataPoints[i].proto()
		if err != nil {
			return nil, err
		}
		points[i] = p
	}
	if m.Sum != nil {
		return &metricspb.Metric{Name: m.Name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: points}}}, nil
	}
	return &metricspb.Metric{Name: m.Name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: points}}}, nil
}

func (p *agentPoint) proto() (*metricspb.NumberDataPoint, error) {
	if p.Time == "" || p.ProtoStart != "" || (p.Double == "") == (p.Int == "") {
		return nil, errors.New("a point with no time, or not one of asDouble and asInt")
	}
	out := &metricspb.NumberDataPoint{}
	var err error
	if out.TimeUnixNano, err = strconv.ParseUint(string(p.Time), 10, 64); err != nil {
		return nil, err
	}
	if p.Start != "" {
		if out.StartTimeUnixNano, err = strconv.ParseUint(string(p.Start), 10, 64); err != nil {
			return nil, err
		}
	}
	if p.Int != "" {
		v, err := p.Int.Int64()
		if err != nil {
			return nil, err
		}
		out.Value = &metricspb.NumberDataPoint_AsInt{AsInt: v}
	} else {
		v, err := p.Double.Float64()
		if err != nil {
			return nil, err
		}
		out.Value = &metricspb.NumberDataPoint_AsDouble{AsDouble: v}
	}
	if len(p.Attributes) > 0 {
		out.Attributes, err = protoAttrs(p.Attributes)
	}
	return out, err
}

func protoAttrs(attrs []agentAttr) ([]*commonpb.KeyValue, error) {
	out := make([]*commonpb.KeyValue, len(attrs))
	for i := range attrs {
		a := &attrs[i]
		if a.Key == "" || (a.Value.String == nil) == (a.Value.Int == "") {
			return nil, fmt.Errorf("attribute %q is not one of stringValue and intValue", a.Key)
		}
		if a.Value.String != nil {
			out[i] = strAttr(a.Key, *a.Value.String)
			continue
		}
		v, err := a.Value.Int.Int64()
		if err != nil {
			return nil, err
		}
		out[i] = intAttr(a.Key, v)
	}
	return out, nil
}
