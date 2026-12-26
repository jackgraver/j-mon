package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/encoding/protowire"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// saveApps stores app metrics and returns the points it refused.
func (s *Server) saveApps(r *http.Request, apps []*metricspb.ResourceMetrics) (protocol.Rejections, error) {
	series, rejected := protocol.DecodeSeries(apps, s.now().Add(s.maxSkew))
	res, err := s.store.SaveSeries(r.Context(), series)
	if err != nil {
		return rejected, err
	}
	rejected.Merge(res.Rejected)
	s.log.InfoContext(r.Context(), "app metrics stored",
		slog.Int("accepted", res.Accepted),
		slog.Int("duplicate", res.Duplicate),
		slog.Int("rejected", rejected.Total()))
	return rejected, nil
}

// exported writes an ExportMetricsServiceResponse in the request's encoding.
// Its only field is partial_success, for points that were refused.
func (s *Server) exported(w http.ResponseWriter, r *http.Request, contentType string, rejected protocol.Rejections) {
	if rejected.Any() {
		s.log.WarnContext(r.Context(), "refused part of a request", slog.String("reason", rejected.String()))
	}
	if strings.HasPrefix(contentType, "application/x-protobuf") {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
		if rejected.Any() {
			if _, err := w.Write(partialSuccess(rejected)); err != nil {
				s.log.WarnContext(r.Context(), "write response", slog.Any("err", err))
			}
		}
		return
	}
	resp := map[string]any{}
	if rejected.Any() {
		resp["partialSuccess"] = map[string]any{
			"rejectedDataPoints": strconv.Itoa(rejected.Total()),
			"errorMessage":       rejected.String(),
		}
	}
	s.write(w, r, http.StatusOK, resp)
}

// partialSuccess encodes the response by hand because its generated type is
// in the collector-service package, which would pull in gRPC.
func partialSuccess(rejected protocol.Rejections) []byte {
	const (
		responsePartialSuccess protowire.Number = 1
		partialRejectedPoints  protowire.Number = 1
		partialErrorMessage    protowire.Number = 2
	)
	var partial []byte
	partial = protowire.AppendTag(partial, partialRejectedPoints, protowire.VarintType)
	partial = protowire.AppendVarint(partial, uint64(rejected.Total()))
	partial = protowire.AppendTag(partial, partialErrorMessage, protowire.BytesType)
	partial = protowire.AppendString(partial, rejected.String())

	resp := protowire.AppendTag(nil, responsePartialSuccess, protowire.BytesType)
	return protowire.AppendBytes(resp, partial)
}

type sourcesBody struct {
	Sources []query.MetricSource `json:"sources"`
}

// handleSources lists everything that has sent app metrics.
func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.source.MetricSources(r.Context())
	if err != nil {
		s.log.ErrorContext(r.Context(), "read metric sources", slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read metric sources")
		return
	}
	if sources == nil {
		sources = []query.MetricSource{}
	}
	s.write(w, r, http.StatusOK, sourcesBody{Sources: sources})
}

type seriesBody struct {
	Series []query.Series `json:"series"`
}

// handleSeries reads one metric over a window: ?metric=, an optional
// ?source=, and ?since= in epoch milliseconds.
func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	metric := params.Get("metric")
	if metric == "" {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, "metric is required")
		return
	}
	since, err := strconv.ParseInt(params.Get("since"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, "since must be a time in epoch milliseconds")
		return
	}
	series, err := s.source.Series(r.Context(), query.SeriesQuery{
		Metric: metric, Source: params.Get("source"), Since: time.UnixMilli(since).UTC(),
	})
	if err != nil {
		s.log.ErrorContext(r.Context(), "read series", slog.String("metric", metric), slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read series")
		return
	}
	if series == nil {
		series = []query.Series{}
	}
	s.write(w, r, http.StatusOK, seriesBody{Series: series})
}
