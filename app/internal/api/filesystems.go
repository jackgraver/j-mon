package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// filesystemsBody is an object for the same reason hostsBody is.
type filesystemsBody struct {
	Filesystems []query.FilesystemSeries `json:"filesystems"`
}

// handleFilesystems returns the thinned history of a host's filesystems:
// ?from= and ?to= (RFC 3339) and ?points=, all required.
func (s *Server) handleFilesystems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, fromErr := time.Parse(time.RFC3339, q.Get("from"))
	to, toErr := time.Parse(time.RFC3339, q.Get("to"))
	points, pointsErr := strconv.Atoi(q.Get("points"))
	if err := errors.Join(fromErr, toErr, pointsErr); err != nil {
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, err.Error())
		return
	}

	id := r.PathValue("id")
	series, err := s.source.FilesystemHistory(r.Context(), id, query.FilesystemFilter{From: from, To: to, Points: points})
	switch {
	case errors.Is(err, query.ErrBadRange):
		s.fail(w, r, http.StatusBadRequest, protocol.CodeInvalid, err.Error())
		return
	case errors.Is(err, query.ErrNoHost):
		s.fail(w, r, http.StatusNotFound, protocol.CodeNotFound, "no such server")
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "read filesystems", slog.String("host", id), slog.Any("err", err))
		s.fail(w, r, http.StatusInternalServerError, protocol.CodeInternal, "could not read filesystems")
		return
	}
	s.write(w, r, http.StatusOK, filesystemsBody{Filesystems: series})
}
