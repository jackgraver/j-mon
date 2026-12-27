package api

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// agentBody is an object for the same reason hostsBody is.
type agentBody struct {
	Changes []query.AgentReading `json:"changes"`
}

// handleAgent returns when a host's agent lost samples or files, of the samples
// received since ?since= (RFC 3339, required).
func (s *Server) handleAgent(w http.ResponseWriter, r *http.Request) {
	since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, err.Error())
		return
	}
	id := r.PathValue("id")
	changes, err := s.source.AgentChanges(r.Context(), id, since)
	switch {
	case errors.Is(err, query.ErrNoHost):
		s.fail(w, r, http.StatusNotFound, protocol.CodeNotFound, "no such server")
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "read agent changes", slog.String("host", id), slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read what the offsite agent lost")
		return
	}
	s.write(w, r, http.StatusOK, agentBody{Changes: changes})
}
