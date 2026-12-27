package view

import "time"

// The formats of the printed views, for the interactive one to share.

func Bytes(n uint64) string { return humanBytes(n) }

func Age(d time.Duration) string { return relAge(d) }

func Spark(values []float64, cells int) string { return spark(values, cells) }
