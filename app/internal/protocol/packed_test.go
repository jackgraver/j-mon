package protocol

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func readPacked(t testing.TB, r *bufio.Reader) (PullFrame, []byte) {
	t.Helper()
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var f PullFrame
	if err := json.Unmarshal(line, &f); err != nil {
		t.Fatal(err)
	}
	if f.Packed == nil {
		return f, nil
	}
	data := make([]byte, f.Packed.Bytes)
	if _, err := io.ReadFull(r, data); err != nil {
		t.Fatal(err)
	}
	return f, data
}

func TestTheAgentsPackedStreamIsRead(t *testing.T) {
	stream, err := os.ReadFile("testdata/agent-packed.bin")
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(bytes.NewReader(stream))
	hello, _ := readPacked(t, r)
	if h := hello.Hello; h == nil || h.Format != PackedFormat || !h.Identifiable() || h.First != 1 || h.Last != 3 {
		t.Fatalf("hello = %+v", h)
	}

	var prev []byte
	var seqs []uint64
	for _, want := range []struct {
		after, cursor uint64
		prev          bool
		resent        uint64
	}{{0, 2, false, 0}, {2, 3, true, 1}} {
		f, data := readPacked(t, r)
		if f.Packed.After != want.after || f.Cursor != want.cursor || f.Packed.Prev != want.prev || f.Packed.Resent != want.resent {
			t.Fatalf("frame = %d, %+v; want %+v", f.Cursor, f.Packed, want)
		}
		if !f.Packed.Intact(f.Cursor, data) {
			t.Fatal("checksum differs from the agent's")
		}
		if f.Packed.Intact(f.Cursor+1, data) {
			t.Fatal("a wrong cursor is not noticed")
		}
		if !want.prev {
			prev = nil
		}
		out, err := UnpackLZ4(bytes.Clone(prev), data, MaxUnpackedBytes)
		if err != nil {
			t.Fatal(err)
		}
		text := out[len(prev):]
		prev = text[max(0, len(text)-LZ4Reach):]
		for len(text) > 0 {
			line, rest, ok := CutBacklogLine(text)
			if !ok || line.AtMs != line.Seq*1000 {
				t.Fatalf("line %d at %d, %v", line.Seq, line.AtMs, ok)
			}
			if _, _, err := ParseAgentFrame([]byte(`{"metrics":{"resourceMetrics":[` + string(line.JSON) + `]}}`)); err != nil {
				t.Fatal(err)
			}
			seqs, text = append(seqs, line.Seq), rest
		}
	}
	if len(seqs) != 3 || seqs[2] != 3 {
		t.Fatalf("seqs = %v", seqs)
	}
}

func block(size uint32, body ...byte) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, size), body...)
}

func TestUnpackLZ4(t *testing.T) {
	// "abcd", then a match of 8 at distance 4, then five literals.
	spec := block(17, append(append([]byte{0x44}, "abcd"...), append([]byte{4, 0, 0x50}, "vwxyz"...)...)...)
	if out, err := UnpackLZ4(nil, spec, 17); err != nil || string(out) != "abcdabcdabcdvwxyz" {
		t.Fatalf("%q, %v", out, err)
	}
	for i := range spec {
		if _, err := UnpackLZ4(nil, spec[:i], 100); err == nil {
			t.Errorf("accepted the first %d bytes alone", i)
		}
	}
	if _, err := UnpackLZ4(nil, spec, 16); !errors.Is(err, errLZ4Large) {
		t.Errorf("over the limit: %v", err)
	}
	// A length no block this short can have must not be allocated.
	lie := block(16<<20, 0)
	if n := testing.AllocsPerRun(10, func() { _, _ = UnpackLZ4(nil, lie, 16<<20) }); n > 0 {
		t.Errorf("%v allocations for a lie", n)
	}
	// A match into what was there before, and one that reaches past it.
	before := block(9, append([]byte{0x00, 4, 0}, append([]byte{0x50}, "vwxyz"...)...)...)
	if out, err := UnpackLZ4([]byte("abcd"), before, 9); err != nil || string(out) != "abcdabcdvwxyz" {
		t.Errorf("%q, %v", out, err)
	}
	if _, err := UnpackLZ4([]byte("abc"), before, 9); err == nil {
		t.Error("accepted a match from before the start")
	}
}

func FuzzUnpackLZ4(f *testing.F) {
	stream, err := os.ReadFile("testdata/agent-packed.bin")
	if err != nil {
		f.Fatal(err)
	}
	r := bufio.NewReader(bytes.NewReader(stream))
	for range 3 {
		if _, data := readPacked(f, r); data != nil {
			f.Add([]byte{}, data)
		}
	}
	f.Add([]byte("abcd"), block(9, 0, 4, 0, 0x50, 'v', 'w', 'x', 'y', 'z'))
	f.Fuzz(func(t *testing.T, before, data []byte) {
		const limit = 1 << 20
		out, err := UnpackLZ4(bytes.Clone(before), data, limit)
		if err != nil {
			return
		}
		if !bytes.HasPrefix(out, before) || len(out)-len(before) != int(binary.LittleEndian.Uint32(data)) || len(out)-len(before) > limit {
			t.Fatalf("%d bytes after %d", len(out), len(before))
		}
	})
}

func FuzzCutBacklogLine(f *testing.F) {
	f.Add([]byte("5\t123\t{}\n6\t124\t{\"a\":\"\\t\"}\n"))
	f.Add([]byte("5\t123"))
	f.Add([]byte("\n\t\t\n"))
	f.Fuzz(func(t *testing.T, text []byte) {
		for len(text) > 0 {
			_, rest, _ := CutBacklogLine(text)
			if len(rest) >= len(text) {
				t.Fatal("no progress")
			}
			text = rest
		}
	})
}

func TestCutBacklogLine(t *testing.T) {
	line, rest, ok := CutBacklogLine([]byte("5\t123\t{\t}\nnext"))
	if !ok || line.Seq != 5 || line.AtMs != 123 || string(line.JSON) != "{\t}" || string(rest) != "next" {
		t.Fatalf("%+v, %q, %v", line, rest, ok)
	}
	for _, bad := range []string{"5\t123\t{}", "5\t{}\n", "x\t1\t{}\n", "-1\t1\t{}\n", "1\t\t{}\n", "\n", "99999999999999999999\t1\t{}\n"} {
		if _, _, ok := CutBacklogLine([]byte(bad)); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestAnswerHello(t *testing.T) {
	held := &BacklogPosition{Seq: 5, AtMs: 99}
	for _, tc := range []struct {
		format int
		held   *BacklogPosition
		conn   string
		want   string
	}{
		{1, held, "ab", "hello format=1 held=5@99 conn=ab"},
		{1, nil, "", "hello format=1"},
		{7, nil, "ab", "hello format=1 conn=ab"},
		{0, nil, "", "hello format=0"},
		{-1, nil, "", "hello format=0"},
	} {
		if got := strings.TrimSuffix(AnswerHello(&Hello{Format: tc.format}, tc.held, tc.conn), "\n"); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
	if (&Hello{}).Identifiable() || (&Hello{Backlog: strings.Repeat("x", 65)}).Identifiable() {
		t.Error("took an unusable backlog id")
	}
}
