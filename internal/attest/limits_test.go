// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package attest

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"hash/crc32"
	"io"
	"runtime"
	"strings"
	"testing"
)

// bigGzip returns a gzip file with about n bytes of content: the line
// repeats.
func bigGzip(t *testing.T, line string, n int) []byte {
	t.Helper()
	chunk := []byte(strings.Repeat(line, (1<<20)/len(line)))
	return repeatGzip(t, "", chunk, (n+len(chunk)-1)/len(chunk), "")
}

// repeatGzip returns a gzip file with one member: head, n times the chunk,
// and tail. It compresses the chunk one time and repeats the compressed
// bytes: with -race, the compression of 200 MiB took about 1 minute.
// The bytes can repeat because a flush ends on a full byte, and the writer
// is new, so they refer only to the chunk itself.
func repeatGzip(t *testing.T, head string, chunk []byte, n int, tail string) []byte {
	t.Helper()
	deflate := func(data []byte, last bool) []byte {
		var b bytes.Buffer
		w, err := flate.NewWriter(&b, flate.BestCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err == nil {
			if last {
				err = w.Close()
			} else {
				err = w.Flush()
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	out := []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255} // the gzip header
	out = append(out, deflate([]byte(head), false)...)
	out = append(out, bytes.Repeat(deflate(chunk, false), n)...)
	out = append(out, deflate([]byte(tail), true)...)
	sum := crc32.NewIEEE()
	_, _ = sum.Write([]byte(head))
	for range n {
		_, _ = sum.Write(chunk)
	}
	_, _ = sum.Write([]byte(tail))
	out = binary.LittleEndian.AppendUint32(out, sum.Sum32())
	return binary.LittleEndian.AppendUint32(out, uint32(len(head)+n*len(chunk)+len(tail)))
}

// The file of repeatGzip is a good gzip file: the reader checks the
// length and the CRC-32 at the end.
func TestRepeatGzip(t *testing.T) {
	r, err := gzip.NewReader(bytes.NewReader(repeatGzip(t, "head", []byte("a chunk, a chunk\n"), 3000, "tail")))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if want := "head" + strings.Repeat("a chunk, a chunk\n", 3000) + "tail"; err != nil || string(got) != want {
		t.Errorf("%d bytes, want %d: %v", len(got), len(want), err)
	}
}

// allocated returns the bytes that fn allocates.
func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// TM-4: a gzip bomb as the exec trace costs no memory at the count.
func TestCountLinesStreams(t *testing.T) {
	bomb := bigGzip(t, "{}\n", 200<<20)
	if len(bomb) > 1<<20 {
		t.Fatalf("the fake is %d bytes, not a bomb", len(bomb))
	}
	var n int
	var err error
	got := allocated(func() { n, err = countLines(bomb) })
	if err != nil {
		t.Fatal(err)
	}
	if want := (200 << 20) / 3; n < want-1 || n > want+(1<<20) {
		t.Errorf("%d lines, want about %d", n, want)
	}
	if got > 4<<20 {
		t.Errorf("countLines allocated %d MiB for 200 MiB of content; it must stream", got>>20)
	}
	// MaxRawBytes stops the count.
	if n, _ := countLines(bigGzip(t, "\n", MaxRawBytes+(8<<20))); n != MaxRawBytes {
		t.Errorf("%d lines past MaxRawBytes, want %d", n, MaxRawBytes)
	}
	// The last line without a newline counts.
	if n, _ := countLines(gz(t, "a\nb")); n != 2 {
		t.Errorf("%d lines, want 2", n)
	}
	if n, _ := countLines(gz(t, "")); n != 0 {
		t.Errorf("%d lines in an empty file", n)
	}
}

// TM-4: one very long line in the flow file costs no memory and is
// skipped; the good lines stay.
func TestParseFlowsLongLine(t *testing.T) {
	b := repeatGzip(t, `{"host":"a.example","addr":"10.0.0.1","port":443}`+"\n"+`{"host":"`,
		bytes.Repeat([]byte("x"), 1<<20), 100,
		`.example","addr":"10.0.0.2","port":443}`+"\n"+`{"host":"b.example","addr":"10.0.0.3","port":443}`+"\n")
	var net []Network
	got := allocated(func() { net, _, _ = ParseFlows(b) })
	if len(net) != 2 || net[0].Hostname != "a.example" || net[1].Hostname != "b.example" {
		t.Errorf("entries %+v, want a.example and b.example", net)
	}
	if got > 8<<20 {
		t.Errorf("ParseFlows allocated %d MiB for one 100 MiB line; it must skip it", got>>20)
	}
}

// TM-4: the distinct destinations have a limit before the sort.
func TestParseFlowsKeyLimit(t *testing.T) {
	var b strings.Builder
	for i := 0; i < MaxFlowKeys+5; i++ {
		b.WriteString(`{"addr":"10.0.0.1","port":` + jsonInt(1+i%65535) + `,"host":"h` + jsonInt(i/65535) + `.example"}` + "\n")
	}
	net, dropped, err := ParseFlows(gz(t, b.String()))
	if err != nil || len(net) != MaxNetwork || dropped != MaxFlowKeys+5-MaxNetwork {
		t.Errorf("%d entries, %d dropped, %v", len(net), dropped, err)
	}
}

// TM-4: the read limits are the plugin limits, not 64 MiB for each file.
func TestReadLimits(t *testing.T) {
	d := ReadLimits("")
	want := map[string]int64{FileExec: MaxExecBytes, FileNet: 512<<10 + limitMargin, FileInventory: 256<<10 + limitMargin,
		FileProfile: 256<<10 + limitMargin, FileSubjects: MaxSubjectsBytes}
	for k, v := range want {
		if d[k] != v {
			t.Errorf("%s: %d, want %d", k, d[k], v)
		}
	}
	if len(d) != len(Files) {
		t.Errorf("%d limits for %d files", len(d), len(Files))
	}
	c := ReadLimits("build=1024,inventory=100,net=2048,profile=x,steps=64,bad")
	if c[FileNet] != 2048<<10+limitMargin || c[FileInventory] != 100<<10+limitMargin || c[FileProfile] != 256<<10+limitMargin {
		t.Errorf("custom limits: %v", c)
	}
	if c := ReadLimits("net=99999"); c[FileNet] != 512<<10+limitMargin {
		t.Errorf("a limit over 65536 KiB: %d", c[FileNet])
	}
}
