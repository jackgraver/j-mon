package api

import (
	"log/slog"
	"net/http"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// targetsBody is an object for the same reason hostsBody is.
type targetsBody struct {
	Targets []query.TargetStatus `json:"targets"`
}

// handleTargets returns how the collector's own pulling is going.
func (s *Server) handleTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := s.source.Targets(r.Context())
	if err != nil {
		s.log.ErrorContext(r.Context(), "read targets", slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read targets")
		return
	}
	if targets == nil {
		targets = []query.TargetStatus{}
	}
	s.write(w, r, http.StatusOK, targetsBody{Targets: targets})
}
