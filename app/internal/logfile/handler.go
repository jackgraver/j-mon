package logfile

import (
	"context"
	"errors"
	"log/slog"
	"sync"
)

// ConnKey is the attribute that carries a connection's id.
const ConnKey = "conn"

type oncePerConn struct {
	slog.Handler
	// seen holds the messages already logged for this connection. It is nil
	// for a logger that isn't about one.
	seen *sync.Map
}

func (h *oncePerConn) Handle(ctx context.Context, r slog.Record) error {
	if h.seen != nil {
		if _, dup := h.seen.LoadOrStore(r.Message, true); dup {
			return nil
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h *oncePerConn) WithAttrs(attrs []slog.Attr) slog.Handler {
	seen := h.seen
	for _, a := range attrs {
		if a.Key == ConnKey {
			seen = &sync.Map{}
		}
	}
	return &oncePerConn{h.Handler.WithAttrs(attrs), seen}
}

func (h *oncePerConn) WithGroup(name string) slog.Handler {
	return &oncePerConn{h.Handler.WithGroup(name), h.seen}
}

// Tee sends each record to every handler that wants its level.
func Tee(handlers ...slog.Handler) slog.Handler { return tee(handlers) }

type tee []slog.Handler

func (t tee) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range t {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (t tee) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range t {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (t tee) WithAttrs(attrs []slog.Attr) slog.Handler {
	return t.each(func(h slog.Handler) slog.Handler { return h.WithAttrs(attrs) })
}

func (t tee) WithGroup(name string) slog.Handler {
	return t.each(func(h slog.Handler) slog.Handler { return h.WithGroup(name) })
}

func (t tee) each(f func(slog.Handler) slog.Handler) slog.Handler {
	out := make(tee, len(t))
	for i, h := range t {
		out[i] = f(h)
	}
	return out
}
