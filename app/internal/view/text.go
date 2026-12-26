package view

import "time"

// The formats of the printed views, for the interactive one to share.

// Bytes renders a byte count in at most 5 visible characters.
func Bytes(n uint64) string { return humanBytes(n) }

// Age renders a duration compactly.
func Age(d time.Duration) string { return relAge(d) }

// Spark renders percentages as a sparkline on a fixed 0-100 scale.
func Spark(values []float64, cells int) string { return spark(values, cells) }
