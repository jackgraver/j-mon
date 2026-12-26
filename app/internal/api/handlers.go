package api

import (
	"errors"
	"io"
	"log/slog"
	"net/http"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// handleMetrics is the OTLP/HTTP metrics receiver: an
// ExportMetricsServiceRequest as OTLP/JSON or binary protobuf, each host in
// it stored as one report.
//
// It is stricter than a pull: one invalid sample rejects the whole request
// with a 400, since a pusher can fix and resend, where a pulled sample is
// discarded so it cannot block the spool behind it. App metrics are refused
// point by point instead: see protocol.DecodeSeries.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()

	body, code, err := s.requestBody(w, r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, code, err.Error())
		return
	}
	defer body.Close()

	raw, err := io.ReadAll(body)
	if err != nil {
		// A body over either limit surfaces here, since both are enforced
		// by the reader being drained.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, errBodyTooLarge) {
			s.fail(w, r, http.StatusRequestEntityTooLarge, protocol.CodeTooLarge,
				"request body exceeds limit; halve the batch and retry")
			return
		}
		s.fail(w, r, http.StatusBadRequest, protocol.CodeMalformed, "reading body: "+err.Error())
		return
	}
	contentType := r.Header.Get("Content-Type")
	req, err := protocol.ParseRequest(raw, contentType)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeMalformed, "malformed OTLP metrics: "+err.Error())
		return
	}
	hostData, apps, rejected := protocol.Split(req)
	reports, _, err := protocol.DecodeRequest(hostData)
	if err != nil && len(apps) == 0 {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, err.Error())
		return
	}

	for i := range reports {
		report := &reports[i]
		if err := report.Validate(); err != nil {
			s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, err.Error())
			return
		}
		if err := s.checkClock(report); err != nil {
			// Logged as well as returned: the collector's operator may
			// notice a skewed agent before the agent's operator does.
			s.log.WarnContext(r.Context(), "rejected report",
				slog.String("host", report.Host.ID),
				slog.String("code", string(protocol.CodeClockSkew)),
				slog.Any("err", err))
			s.fail(w, r, http.StatusBadRequest, protocol.CodeClockSkew, err.Error())
			return
		}
	}

	for i := range reports {
		report := &reports[i]
		resp, err := s.store.SaveReport(r.Context(), report, s.now())
		if err != nil {
			// Storage failure is ours, not the sender's: 5xx tells it to
			// keep the batch and retry rather than discard it as rejected.
			s.log.ErrorContext(r.Context(), "save report",
				slog.String("host", report.Host.ID),
				slog.Int("samples", len(report.Samples)),
				slog.Any("err", err))
			s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not store report")
			return
		}
		s.log.InfoContext(r.Context(), "report stored",
			slog.String("host", report.Host.ID),
			slog.Int("accepted", resp.Accepted),
			slog.Int("duplicate", resp.Duplicate))
	}

	if len(apps) > 0 {
		refused, err := s.saveApps(r, apps)
		if err != nil {
			s.log.ErrorContext(r.Context(), "save app metrics", slog.Any("err", err))
			s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not store app metrics")
			return
		}
		rejected.Merge(refused)
	}
	s.exported(w, r, contentType, rejected)
}

// hostsBody wraps the overview so the response is a JSON object and can grow
// fields later without breaking clients that already parse it.
type hostsBody struct {
	Hosts []query.HostStatus `json:"hosts"`
}

// handleHosts returns every host with recent samples.
func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request) {
	n, err := history(r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, "history must be an integer")
		return
	}

	hosts, err := s.source.Overview(r.Context(), n)
	if err != nil {
		s.log.ErrorContext(r.Context(), "read overview", slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read hosts")
		return
	}
	if hosts == nil {
		hosts = []query.HostStatus{}
	}
	s.write(w, r, http.StatusOK, hostsBody{Hosts: hosts})
}

// handleHost returns one host with recent samples.
func (s *Server) handleHost(w http.ResponseWriter, r *http.Request) {
	n, err := history(r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, "history must be an integer")
		return
	}

	id := r.PathValue("id")
	host, err := s.source.Host(r.Context(), id, n)
	switch {
	case errors.Is(err, query.ErrNoHost):
		s.fail(w, r, http.StatusNotFound, protocol.CodeNotFound, "no such host")
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "read host", slog.String("host", id), slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read host")
		return
	}
	s.write(w, r, http.StatusOK, host)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.write(w, r, http.StatusOK, map[string]string{"status": "ok", "protocol": protocol.Version})
}
