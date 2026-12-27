package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// pullsBody is an object for the same reason hostsBody is.
type pullsBody struct {
	Pulls []query.Pull `json:"pulls"`
}

// handlePulls returns the newest pulls: ?limit= of them (required), and only
// those of ?server= if given.
func (s *Server) handlePulls(w http.ResponseWriter, r *http.Request) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 || limit > query.MaxPulls {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, fmt.Sprintf("limit must be from 1 to %d", query.MaxPulls))
		return
	}
	pulls, err := s.source.Pulls(r.Context(), query.PullFilter{Server: r.URL.Query().Get("server"), Limit: limit})
	if err != nil {
		s.log.ErrorContext(r.Context(), "read pulls", slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read pulls")
		return
	}
	s.write(w, r, http.StatusOK, pullsBody{Pulls: pulls})
}
