package pull

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage"
)

const hello = `{"hello":{"format":1,"backlog":"b-1","first":1,"last":9}}` + "\n"

// lz4Literals is text as an LZ4 block with nothing compressed.
func lz4Literals(text string) []byte {
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(text)))
	if len(text) < 15 {
		return append(append(out, byte(len(text)<<4)), text...)
	}
	out = append(out, 0xf0)
	n := len(text) - 15
	for ; n >= 255; n -= 255 {
		out = append(out, 255)
	}
	return append(append(out, byte(n)), text...)
}

func at(seq uint64) time.Time { return now.Add(time.Duration(seq) * time.Second) }

func backlogLine(t *testing.T, seq uint64) string {
	t.Helper()
	metrics, err := protocol.MarshalJSON(protocol.Encode(&protocol.Report{
		Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{sample(at(seq))},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var req struct{ ResourceMetrics json.RawMessage }
	if err := json.Unmarshal(metrics, &req); err != nil {
		t.Fatal(err)
	}
	list := string(req.ResourceMetrics)
	return fmt.Sprintf("%d\t%d\t%s\n", seq, at(seq).UnixMilli(), list[1:len(list)-1])
}

func packedText(resent, after, cursor uint64, text string) string {
	data := lz4Literals(text)
	var head []byte
	for _, n := range []uint64{after, cursor, resent} {
		head = binary.LittleEndian.AppendUint64(head, n)
	}
	crc := crc32.ChecksumIEEE(append(head, data...))
	return fmt.Sprintf(`{"cursor":%d,"packed":{"after":%d,"bytes":%d,"crc32":%d,"resent":%d}}`+"\n%s",
		cursor, after, len(data), crc, resent, data)
}

func packedFrame(t *testing.T, after, cursor uint64) string { return resentFrame(t, 0, after, cursor) }

// resentFrame has every sample after after, up to cursor.
func resentFrame(t *testing.T, resent, after, cursor uint64) string {
	var text strings.Builder
	for seq := after + 1; seq <= cursor; seq++ {
		text.WriteString(backlogLine(t, seq))
	}
	return packedText(resent, after, cursor, text.String())
}

func damage(frame string) string { return frame[:len(frame)-5] + "?" + frame[len(frame)-4:] }

// hangUp at the end of what the agent writes closes the connection.
const hangUp = "<hang up>"

// converse runs receive against a script: what the agent writes at first, and
// then in reply to each line from the collector.
func converse(t *testing.T, store Ingester, first string, replies map[string][]string) (res Result, said []string, log string, err error) {
	t.Helper()
	fromAgent, agentOut := io.Pipe()
	agentIn, toAgent := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer agentOut.Close()
		out := make(chan string, 100)
		defer close(out)
		go func() {
			for text := range out {
				text, ends := strings.CutSuffix(text, hangUp)
				_, _ = io.WriteString(agentOut, text)
				if ends {
					agentOut.Close()
				}
			}
		}()
		out <- first
		in := bufio.NewScanner(agentIn)
		for in.Scan() {
			said = append(said, in.Text())
			if next := replies[in.Text()]; len(next) > 0 {
				out <- next[0]
				replies[in.Text()] = next[1:]
			}
		}
	}()
	var logged strings.Builder
	o := Options{Target: Local, ConnID: "abc", MaxClockSkew: 24 * time.Hour, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&logged, nil))}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { fromAgent.Close() })
	defer stop()
	_, err = receive(ctx, store, o, fromAgent, toAgent, func() { toAgent.Close() }, &res)
	toAgent.Close()
	fromAgent.Close()
	<-done
	if ctx.Err() != nil {
		t.Fatalf("hung after %q", said)
	}
	return res, said, logged.String(), err
}

func position(t *testing.T, store *storage.Store) protocol.BacklogPosition {
	t.Helper()
	p, err := store.BacklogPosition(context.Background(), "b-1")
	if err != nil {
		t.Fatal(err)
	}
	if p == nil {
		return protocol.BacklogPosition{}
	}
	return *p
}

func wantSaid(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("collector said %q, want %q", got, want)
	}
}

func TestPackedFramesAreSavedWithTheirPosition(t *testing.T) {
	store := openStore(t)
	res, said, _, err := converse(t, store, hello+packedFrame(t, 0, 3)+packedFrame(t, 3, 4)+caughtUp+"\n", nil)
	if err != nil || res.Accepted != 4 || !res.CaughtUp || res.Cursor != 4 {
		t.Fatalf("%+v, %v", res, err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "ack 3", "ack 4")
	if p := position(t, store); p.Seq != 4 || p.AtMs != uint64(at(4).UnixMilli()) {
		t.Fatalf("position = %+v", p)
	}

	// Next time it says so. What only refreshes the process list moves nothing.
	refresh := strings.Replace(backlogLine(t, 6), fmt.Sprint(at(6).UnixMilli())+"\t", "0\t", 1)
	_, said, _, err = converse(t, store, hello+packedText(0, 4, 4, refresh)+caughtUp+"\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, said, fmt.Sprintf("hello format=1 held=4@%d conn=abc", at(4).UnixMilli()), "ack 4")
	if p := position(t, store); p.Seq != 4 {
		t.Fatalf("position = %+v", p)
	}
}

func TestADamagedFrameIsAskedForAgain(t *testing.T) {
	store := openStore(t)
	// Those after it are already on their way, and so is the end.
	first := hello + packedFrame(t, 0, 2) + damage(packedFrame(t, 2, 4)) + packedFrame(t, 4, 6) + caughtUp + "\n"
	res, said, log, err := converse(t, store, first, map[string][]string{
		"resend 2": {
			damage(resentFrame(t, 1, 2, 4)) + resentFrame(t, 1, 4, 6) + caughtUp + "\n",
			resentFrame(t, 2, 2, 4) + resentFrame(t, 2, 4, 6) + caughtUp + "\n",
		},
	})
	if err != nil || res.Accepted != 6 || res.Duplicate != 0 || !res.CaughtUp {
		t.Fatalf("%+v, %v", res, err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "ack 2", "resend 2", "resend 2", "ack 4", "ack 6")
	if !strings.Contains(log, "arrived damaged") {
		t.Errorf("log = %s", log)
	}
}

func TestNothingInADamagedFrameIsBelieved(t *testing.T) {
	store := openStore(t)
	// The first frame, claiming to come after 6 rather than 4. Asking for what
	// comes after 6 would skip two samples.
	lie := strings.Replace(packedFrame(t, 4, 8), `"after":4`, `"after":6`, 1)
	res, said, _, err := converse(t, store, hello+lie+packedFrame(t, 8, 9)+caughtUp+"\n", map[string][]string{
		"resend 0": {resentFrame(t, 1, 4, 8) + resentFrame(t, 1, 8, 9) + caughtUp + "\n"},
	})
	if err != nil || res.Accepted != 5 {
		t.Fatalf("%+v, %v", res, err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "resend 0", "ack 8", "ack 9")
}

func TestADamagedReplyIsNotTakenForAnOldFrame(t *testing.T) {
	store := openStore(t)
	disguised := strings.Replace(resentFrame(t, 1, 4, 8), `"resent":1`, `"resend":1`, 1)
	res, said, _, err := converse(t, store, hello+damage(packedFrame(t, 4, 8))+packedFrame(t, 8, 9), map[string][]string{
		"resend 0": {
			disguised + resentFrame(t, 1, 8, 9),
			resentFrame(t, 2, 4, 8) + resentFrame(t, 2, 8, 9) + caughtUp + "\n",
		},
	})
	if err != nil || res.Accepted != 5 {
		t.Fatalf("%+v, %v", res, err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "resend 0", "resend 0", "ack 8", "ack 9")
}

func TestDamageThatDoesNotGoAwayEndsTheConnection(t *testing.T) {
	store := openStore(t)
	bad := func(resent uint64) string { return damage(resentFrame(t, resent, 2, 4)) }
	res, said, _, err := converse(t, store, hello+packedFrame(t, 0, 2)+bad(0), map[string][]string{"resend 2": {bad(1), bad(2), bad(3), bad(4)}})
	if err == nil || !strings.Contains(err.Error(), "damaged 4 times") {
		t.Fatalf("err = %v", err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "ack 2", "resend 2", "resend 2", "resend 2")
	if res.Accepted != 2 || position(t, store).Seq != 2 {
		t.Fatalf("%+v at %+v", res, position(t, store))
	}
}

func TestWhatCannotBeTrustedEndsTheConnection(t *testing.T) {
	big := binary.LittleEndian.AppendUint32(nil, 1<<31)
	for name, tc := range map[string]struct{ stream, want string }{
		"too long":    {fmt.Sprintf(`{"cursor":1,"packed":{"after":0,"bytes":%d,"crc32":0}}`+"\n", protocol.MaxPackedBytes+1), "at most"},
		"negative":    {`{"cursor":1,"packed":{"after":0,"bytes":-1,"crc32":0}}` + "\n", "at most"},
		"cut off":     {packedFrame(t, 0, 2)[:300] + hangUp, "part way through"},
		"one missing": {packedFrame(t, 0, 2) + packedFrame(t, 3, 4), "without sending those between"},
	} {
		t.Run(name, func(t *testing.T) {
			_, said, _, err := converse(t, openStore(t), hello+tc.stream, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(strings.Join(said, " "), "ack 4") {
				t.Fatal("acked past a gap")
			}
		})
	}
	if _, err := protocol.UnpackLZ4(nil, big, protocol.MaxUnpackedBytes); err == nil {
		t.Fatal("unpacked 2 GiB")
	}
}

func TestABadLineCostsOnlyItself(t *testing.T) {
	store := openStore(t)
	text := backlogLine(t, 1) + "2\t5\t{\"broken\n" + "nonsense\n" + backlogLine(t, 4)
	res, said, _, err := converse(t, store, hello+packedText(0, 0, 4, text)+caughtUp+"\n", nil)
	if err != nil || res.Accepted != 2 || res.Rejected != 2 {
		t.Fatalf("%+v, %v", res, err)
	}
	wantSaid(t, said, "hello format=1 conn=abc", "ack 4")

	// Nothing to save, but the position still moves.
	if _, _, _, err := converse(t, store, hello+packedText(0, 4, 5, "5\t77\t{}\n")+caughtUp+"\n", nil); err != nil {
		t.Fatal(err)
	}
	if p := position(t, store); p.Seq != 5 || p.AtMs != 77 {
		t.Fatalf("position = %+v", p)
	}
}

func TestNoPositionIsKeptForWhatWasNotSaved(t *testing.T) {
	store := openStore(t)
	_, said, _, err := converse(t, &fullAfter{store, 1}, hello+packedFrame(t, 0, 2)+packedFrame(t, 2, 4), nil)
	if err == nil {
		t.Fatal("no error")
	}
	wantSaid(t, said, "hello format=1 conn=abc", "ack 2")
	if p := position(t, store); p.Seq != 2 {
		t.Fatalf("position = %+v", p)
	}
}

func TestADamagedFileIsLogged(t *testing.T) {
	_, _, log, err := converse(t, openStore(t), hello+`{"damaged":"7.seg.lz"}`+"\n"+packedFrame(t, 0, 1)+caughtUp+"\n", nil)
	if err != nil || !strings.Contains(log, "7.seg.lz") {
		t.Fatalf("%v, %s", err, log)
	}
}

// counting is a command that adds a line to a file each time it runs.
func counting(t *testing.T, script string) (cmd string, runs func() int) {
	file := filepath.Join(t.TempDir(), "runs")
	return fmt.Sprintf("f() { echo run >> %q; %s; }; f", file, script), func() int {
		b, _ := os.ReadFile(file)
		return strings.Count(string(b), "\n")
	}
}

func TestACommandThatRejectsTheFlagIsRunWithoutIt(t *testing.T) {
	var log strings.Builder
	good := frame(t, 1, sample(now))
	cmd, runs := counting(t, fmt.Sprintf(`[ $# = 0 ] || { echo "unknown option" >&2; return 2; }; echo '%s'; echo '%s'; cat >/dev/null`, good, caughtUp))
	for i, want := range []int{2, 3} {
		res, err := Run(context.Background(), openStore(t), Options{Target: Local, AgentCommand: cmd,
			Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(&log, nil))})
		if err != nil || res.Accepted != 1 {
			t.Fatalf("%+v, %v", res, err)
		}
		if runs() != want {
			t.Fatalf("pull %d: the command has run %d times, want %d", i+1, runs(), want)
		}
	}
	if !strings.Contains(log.String(), "unknown option") {
		t.Errorf("log = %s", log.String())
	}
}

func TestOtherFailuresAreNotRetried(t *testing.T) {
	for name, tc := range map[string]struct {
		script, want string
		runs         int
	}{
		"ssh failed":           {"echo no route to host >&2; return 255", "no route to host", 1},
		"not found":            {"no-such-j-mon-agent", "not found", 1},
		"agent failed":         {"echo 'j-mon-agent export: no spool at /x' >&2; return 1", "no spool at", 1},
		"cut off":              {fmt.Sprintf("echo '%s'; read -r _; return 1", frame(t, 1, sample(now))), "exit status 1", 1},
		"cut off in the hello": {`printf '{"hello":{"form'; return 1`, "not a pull frame", 1},
		"damaged hello":        {`echo '{"hello":{"format":!}}'; return 1`, "not a pull frame", 1},
		// Tried without the flag, and still reported as it is.
		"fails both ways": {"echo sorry $# >&2; return 3", "sorry 0", 2},
	} {
		t.Run(name, func(t *testing.T) {
			cmd, runs := counting(t, tc.script)
			_, err := run(t, openStore(t), cmd)
			if err == nil || !strings.Contains(err.Error(), tc.want) || runs() != tc.runs {
				t.Fatalf("%d runs, %v", runs(), err)
			}
		})
	}
}

func TestASilentAgentIsNotWaitedForForever(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), openStore(t), Options{Target: Local, AgentCommand: "exec sleep 60 #", Stall: 50 * time.Millisecond})
	if !errors.Is(err, errStalled) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %s", took)
	}
}
