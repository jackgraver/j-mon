package query

import (
	"errors"
	"fmt"
	"time"
)

// FilesystemReading is one filesystem at one moment.
type FilesystemReading struct {
	At time.Time `json:"at"`
	Filesystem
}

// FilesystemSeries is one filesystem's history.
type FilesystemSeries struct {
	MountPoint string `json:"mount_point"`
	// Readings are newest first, like HostStatus.Samples.
	Readings []FilesystemReading `json:"readings"`
}

// FilesystemFilter divides (From, To] into Points equal slices. Each is
// represented by its newest sample; one without samples is left out.
type FilesystemFilter struct {
	From, To time.Time
	Points   int
}

// MaxFilesystemPoints is the most a FilesystemFilter may ask for.
const MaxFilesystemPoints = 1000

// ErrBadRange is returned for a filter that selects nothing sensible.
var ErrBadRange = errors.New("bad range")

// Validate returns ErrBadRange, with the reason, if f cannot be answered.
func (f FilesystemFilter) Validate() error {
	switch {
	case f.From.IsZero() || f.To.IsZero():
		return fmt.Errorf("%w: from and to are both needed", ErrBadRange)
	case f.Points < 1 || f.Points > MaxFilesystemPoints:
		return fmt.Errorf("%w: points must be 1 to %d", ErrBadRange, MaxFilesystemPoints)
	case f.To.Sub(f.From) < time.Duration(f.Points)*time.Millisecond:
		return fmt.Errorf("%w: from must be before to", ErrBadRange)
	}
	return nil
}
