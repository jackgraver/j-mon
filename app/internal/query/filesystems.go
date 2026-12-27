package query

import (
	"errors"
	"fmt"
	"time"
)

type FilesystemReading struct {
	At time.Time `json:"at"`
	Filesystem
}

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

const MaxFilesystemPoints = 1000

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
