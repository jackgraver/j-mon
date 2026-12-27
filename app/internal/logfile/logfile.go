// Package logfile is the collector's log file: JSON lines, which `j-mon logs`
// reads, in a file of limited size that several j-mon processes may share.
package logfile

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

// MaxBytes is the size the file is rotated at. One rotated file is kept, so
// the log takes up at most twice this.
const MaxBytes = 5 << 20

// File is a log file open for appending. When it is full it is renamed to
// path.1, replacing the last one.
type File struct {
	path string
	max  int64

	mu sync.Mutex
	f  *os.File
}

// Open opens (creating if needed) the log file at path.
func Open(path string, max int64) (*File, error) {
	l := &File{path: path, max: max}
	if err := l.reopen(); err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	return l, nil
}

func (l *File) reopen() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if l.f != nil {
		l.f.Close()
	}
	l.f = f
	return nil
}

// Write appends p, which should be whole lines, in one piece.
func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		n, done, err := l.tryWrite(p)
		if done || err != nil {
			return n, err
		}
		if err := l.reopen(); err != nil {
			return 0, err
		}
	}
}

// tryWrite is not done if the open file is no longer the one at path. The
// lock is on the open file, so only a process holding the lock of the file at
// path may rename it, and whoever was waiting for that lock finds out here.
func (l *File) tryWrite(p []byte) (n int, done bool, err error) {
	if err := lock(l.f); err != nil {
		return 0, false, err
	}
	defer unlock(l.f)

	open, err := l.f.Stat()
	if err != nil {
		return 0, false, err
	}
	current, err := os.Stat(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !os.SameFile(open, current) {
		return 0, false, nil
	}
	if open.Size() > 0 && open.Size()+int64(len(p)) > l.max {
		return 0, false, os.Rename(l.path, l.path+".1")
	}
	n, err = l.f.Write(p)
	return n, true, err
}

func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

// Handler writes log records to l. Records about one connection, which carry
// ConnKey, are limited to the first of each message, so that an agent sending
// one bad sample after another can't fill the log.
func (l *File) Handler() slog.Handler {
	return &oncePerConn{Handler: slog.NewJSONHandler(l, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() == slog.KindDuration {
				a.Value = slog.StringValue(a.Value.Duration().String())
			}
			return a
		},
	})}
}
