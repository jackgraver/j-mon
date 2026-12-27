//go:build !unix

package logfile

import "os"

// Without flock, two processes rotating at the same moment can lose lines.
func lock(*os.File) error { return nil }

func unlock(*os.File) {}
