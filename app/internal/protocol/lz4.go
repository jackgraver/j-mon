package protocol

import (
	"encoding/binary"
	"errors"
)

const (
	lz4MinMatch = 4
	// lz4MaxRatio is the most a block can expand by.
	lz4MaxRatio = 255
	// LZ4Reach is how far back a match can refer.
	LZ4Reach = 65535
)

var (
	errLZ4      = errors.New("damaged LZ4 block")
	errLZ4Large = errors.New("LZ4 block unpacks to more than is allowed")
)

// UnpackLZ4 appends to out what block unpacks to: a standard LZ4 block behind
// its unpacked length as a little-endian uint32, as the agent's lz.rs makes.
// What is already in out can be referred to by the block. No more than limit
// bytes are added, and the length is checked before anything is allocated.
//
// It is here, rather than in a dependency, because the format is frozen and
// this is all there is to reading it, with every access bounds-checked.
func UnpackLZ4(out, block []byte, limit int) ([]byte, error) {
	if len(block) < 4 {
		return nil, errLZ4
	}
	size64, src := uint64(binary.LittleEndian.Uint32(block)), block[4:]
	if size64 > uint64(limit) {
		return nil, errLZ4Large
	}
	if size64 > uint64(len(src))*lz4MaxRatio {
		return nil, errLZ4
	}
	end := len(out) + int(size64)
	if cap(out) < end {
		out = append(make([]byte, 0, end), out...)
	}

	for len(src) > 0 {
		token := src[0]
		literals, rest, ok := lz4Length(src[1:], token>>4)
		if !ok || literals > len(rest) || literals > end-len(out) {
			return nil, errLZ4
		}
		out = append(out, rest[:literals]...)
		if src = rest[literals:]; len(src) == 0 {
			if len(out) != end {
				return nil, errLZ4
			}
			return out, nil
		}

		if len(src) < 2 {
			return nil, errLZ4
		}
		distance := int(binary.LittleEndian.Uint16(src))
		length, rest, ok := lz4Length(src[2:], token&15)
		length += lz4MinMatch
		if !ok || distance == 0 || distance > len(out) || length > end-len(out) {
			return nil, errLZ4
		}
		src = rest
		// A match may overlap its own output, so copy at most what exists.
		for from := len(out) - distance; length > 0; {
			n := min(length, len(out)-from)
			out = append(out, out[from:from+n]...)
			length -= n
		}
	}
	return nil, errLZ4
}

func lz4Length(src []byte, nibble byte) (length int, rest []byte, ok bool) {
	length = int(nibble)
	if nibble < 15 {
		return length, src, true
	}
	for i, b := range src {
		length += int(b)
		if b != 255 {
			return length, src[i+1:], true
		}
	}
	return 0, nil, false
}
