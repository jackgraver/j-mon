package query

import "errors"

// ErrNoHost is returned by Source.Host when the requested id is not known to
// the collector.
var ErrNoHost = errors.New("no such server")

// ErrNoPullHistory is returned by Source.Pulls when the collector is from
// before there was one.
var ErrNoPullHistory = errors.New("the remote collector is too old to keep a history of pulls")
