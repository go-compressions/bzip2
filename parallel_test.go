// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// withKnobs sets the parallel decoder's package variables for one test.
func withKnobs(t testing.TB, probe, maxSeg int) {
	t.Helper()
	p, m := parProbe, parMaxSegment
	parProbe, parMaxSegment = probe, maxSeg
	t.Cleanup(func() { parProbe, parMaxSegment = p, m })
}

// words is a vocabulary: text made of it has blocks that are neither trivial nor
// random.
var words = [][]byte{
	[]byte("the "), []byte("block "), []byte("magic "), []byte("bzip2 "), []byte("stream\n"),
	[]byte("parallel "), []byte("decoder "), []byte("falls "), []byte("back "), []byte("to "),
	[]byte("serial "), []byte("when "), []byte("a "), []byte("chain "), []byte("breaks "),
}

func text(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 99))
	b := make([]byte, 0, n+16)
	for len(b) < n {
		b = append(b, words[r.IntN(len(words))]...)
	}
	return b[:n]
}

func encodeWith(t testing.TB, data []byte, level, conc int) []byte {
	t.Helper()
	var out bytes.Buffer
	z, err := NewWriterOptions(&out, WithLevel(level), WithConcurrency(conc))
	if err != nil {
		t.Fatal(err)
	}
	for p := data; len(p) > 0; {
		n := min(len(p), 70001) // an odd size, so block ends fall anywhere
		if _, err := z.Write(p[:n]); err != nil {
			t.Fatal(err)
		}
		p = p[n:]
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestParallelEncoderIsByteIdentical: the output is the serial output, byte for
// byte, whatever the concurrency, the level, the input and the shape of the
// Write calls.
func TestParallelEncoderIsByteIdentical(t *testing.T) {
	inputs := map[string][]byte{
		"empty":      {},
		"one":        []byte("a"),
		"text":       text(1<<20, 1),
		"limit-1":    text(100000-19-1, 2),
		"limit":      text(100000-19, 3),
		"limit+1":    text(100000-19+1, 4),
		"two-blocks": text(2*(100000-19), 5),
	}
	for name, d := range adversarial(1 << 19) {
		inputs["adversarial-"+name] = d
	}
	for name, d := range inputs {
		for _, level := range []int{1, 9} {
			want := encodeWith(t, d, level, 1)
			for _, conc := range []int{2, 3, 8} {
				got := encodeWith(t, d, level, conc)
				if !bytes.Equal(got, want) {
					t.Fatalf("%s level %d concurrency %d: %d bytes, serial is %d, or they differ", name, level, conc, len(got), len(want))
				}
			}
		}
	}
}

// TestParallelEncoderDefaultsToGOMAXPROCS: the default and any n below 1 mean
// GOMAXPROCS, and 1 is the serial path.
func TestParallelEncoderDefaultsToGOMAXPROCS(t *testing.T) {
	prev := runtime.GOMAXPROCS(3)
	defer runtime.GOMAXPROCS(prev)
	z := NewWriter(io.Discard)
	if z.par == nil || z.par.n != 3 {
		t.Fatalf("default writer: %+v, want a pool of 3", z.par)
	}
	for _, n := range []int{0, -4} {
		z, err := NewWriterOptions(io.Discard, WithConcurrency(n))
		if err != nil || z.par == nil || z.par.n != 3 {
			t.Fatalf("WithConcurrency(%d): %+v, %v", n, z.par, err)
		}
	}
	z, err := NewWriterOptions(io.Discard, WithConcurrency(1))
	if err != nil || z.par != nil {
		t.Fatalf("WithConcurrency(1) must be the serial path: %+v, %v", z.par, err)
	}
	if _, err := NewWriterOptions(io.Discard, WithLevel(10)); err == nil {
		t.Fatal("level 10 accepted")
	}
	runtime.GOMAXPROCS(1)
	if z := NewWriter(io.Discard); z.par != nil {
		t.Fatal("GOMAXPROCS=1 must be the serial path")
	}
}

// TestParallelEncoderBoundsItsMemory: at most n blocks exist at once, each with
// the buffer of its level and no other, and nothing is left in flight.
func TestParallelEncoderBoundsItsMemory(t *testing.T) {
	const level = 1
	for _, n := range []int{2, 3} {
		var out bytes.Buffer
		z, _ := NewWriterOptions(&out, WithLevel(level), WithConcurrency(n))
		if _, err := z.Write(text(1<<20, 6)); err != nil {
			t.Fatal(err)
		}
		if cap(z.block) != level*100000 {
			t.Fatalf("block buffer moved: cap %d", cap(z.block))
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		p := z.par
		if p.created != n || len(p.pend) != 0 {
			t.Fatalf("n=%d: created %d contexts, %d still in flight", n, p.created, len(p.pend))
		}
	}
}

type budgetWriter struct {
	ok  int // writes that succeed
	err error
}

func (f *budgetWriter) Write(p []byte) (int, error) {
	if f.ok == 0 {
		return 0, f.err
	}
	f.ok--
	return len(p), nil
}

// TestParallelEncoderReportsAWriteError: a failing destination is reported, with
// the same error as the serial writer, wherever it starts failing.
func TestParallelEncoderReportsAWriteError(t *testing.T) {
	boom := errors.New("boom")
	data := text(500000, 7)
	for ok := range 4 {
		for _, conc := range []int{1, 3} {
			z, _ := NewWriterOptions(&budgetWriter{ok: ok, err: boom}, WithLevel(1), WithConcurrency(conc))
			_, err := z.Write(data)
			if cerr := z.Close(); err == nil {
				err = cerr
			}
			if !errors.Is(err, boom) {
				t.Fatalf("ok=%d conc=%d: got %v, want %v", ok, conc, err, boom)
			}
		}
	}
}

// ---------------------------------------------------------------- decoder

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(r) }

// sameAsSerial decodes stream serially and in parallel and demands the same
// bytes and the same error.
func sameAsSerial(t testing.TB, name string, stream []byte, workers int) {
	t.Helper()
	want, wantErr := readAll(NewReaderOptions(bytes.NewReader(stream), WithConcurrency(1)))
	r := NewReaderOptions(bytes.NewReader(stream), WithConcurrency(workers))
	got, gotErr := readAll(r)
	_ = r.Close()
	if !bytes.Equal(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("%s (workers %d): parallel gave %d bytes, %v; serial gave %d bytes, %v",
			name, workers, len(got), gotErr, len(want), wantErr)
	}
}

func TestParallelDecoderMatchesSerial(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	plain := text(450000, 11)
	one := encodeWith(t, plain, 1, 1)               // several blocks
	level9 := encodeWith(t, text(150000, 12), 9, 1) // one block of 150000
	empty := encodeWith(t, nil, 9, 1)
	two := append(append([]byte{}, one...), level9...) // two streams
	for name, s := range map[string][]byte{
		"multi-block":  one,
		"one-block":    level9,
		"empty":        empty,
		"two-streams":  two,
		"three":        append(append([]byte{}, two...), empty...),
		"empty-first":  append(append([]byte{}, empty...), one...),
		"empty-pair":   append(append([]byte{}, empty...), empty...),
		"nothing":      {},
		"header-only":  []byte("BZh9"),
		"garbage":      text(1000, 13),
		"bad-level":    append([]byte("BZh0"), one[4:]...),
		"not-a-stream": append([]byte("BZx9"), one[4:]...),
		// A level-1 header over a block that is larger than that.
		"block-too-big": append([]byte("BZh1"), level9[4:]...),
		"trail-1":       append(append([]byte{}, one...), 'x'),
		"trail-BZ":      append(append([]byte{}, one...), 'B', 'Z'),
		"trail-BZh9":    append(append([]byte{}, one...), 'B', 'Z', 'h', '9'),
		"trail-junk":    append(append([]byte{}, one...), text(500, 14)...),
		"trail-zeros":   append(append([]byte{}, one...), make([]byte, 700)...),
		"trail-half":    append(append([]byte{}, one...), level9[:len(level9)/2]...),
	} {
		for _, w := range []int{2, 3, 8} {
			sameAsSerial(t, name, s, w)
		}
	}
	// The parallel path is the one taken, not a silent fall back.
	for name, s := range map[string][]byte{"multi-block": one, "two-streams": two} {
		r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
		buf := make([]byte, 999)
		for {
			_, err := r.Read(buf)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(name, err)
			}
			if r.par == nil {
				t.Fatalf("%s: fell back to the serial decoder on a valid stream", name)
			}
		}
	}
}

// TestParallelDecoderCorruption: a flipped byte at many places, and a truncation
// at many places, give the serial decoder's bytes and error.
func TestParallelDecoderCorruption(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	s := encodeWith(t, text(300000, 15), 1, 1)
	step := max(1, len(s)/150)
	if testing.Short() {
		step *= 4
	}
	at := func(i int) bool { return i < 40 || i >= len(s)-40 || i%step == 0 }
	for i := range s {
		if !at(i) {
			continue
		}
		c := append([]byte{}, s...)
		c[i] ^= 0x5a
		sameAsSerial(t, fmt.Sprintf("flip byte %d", i), c, 2)
		sameAsSerial(t, fmt.Sprintf("truncate at %d", i), s[:i], 2)
	}
	// The first block's own CRC, and the stream's.
	c := append([]byte{}, s...)
	c[10] ^= 1
	sameAsSerial(t, "block crc", c, 3)
	r := NewReaderOptions(bytes.NewReader(c), WithConcurrency(3))
	if _, err := readAll(r); err == nil || err.Error() != "bzip2 data invalid: block checksum mismatch" && !bytes.Contains([]byte(err.Error()), []byte("checksum")) {
		t.Fatalf("a wrong block CRC gave %v", err)
	}
	c = append([]byte{}, s...)
	c[len(c)-1] ^= 1
	sameAsSerial(t, "stream crc", c, 3)
}

// thenFail yields data and then err instead of io.EOF.
func thenFail(data []byte, err error) io.Reader {
	return io.MultiReader(bytes.NewReader(data), iotest.ErrReader(err))
}

// stalls yields data and then nothing, forever, without an error.
type stalls struct{ data []byte }

func (s *stalls) Read(p []byte) (int, error) {
	n := copy(p, s.data)
	s.data = s.data[n:]
	return n, nil
}

func TestParallelDecoderSourceErrors(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	s := encodeWith(t, text(250000, 16), 1, 1)
	boom := errors.New("boom")
	for name, mk := range map[string]func() io.Reader{
		"error after the end":   func() io.Reader { return thenFail(s, boom) },
		"error mid-stream":      func() io.Reader { return thenFail(s[:len(s)/2], boom) },
		"error after 1 byte":    func() io.Reader { return thenFail(s[:1], boom) },
		"stall after the end":   func() io.Reader { return &stalls{data: s} },
		"stall mid-stream":      func() io.Reader { return &stalls{data: s[:len(s)/2]} },
		"one byte at a time":    func() io.Reader { return iotest.OneByteReader(bytes.NewReader(s[:6000])) },
		"data with eof":         func() io.Reader { return iotest.DataErrReader(bytes.NewReader(s)) },
		"half reads":            func() io.Reader { return iotest.HalfReader(bytes.NewReader(s)) },
		"error after full data": func() io.Reader { return iotest.DataErrReader(thenFail(s, boom)) },
	} {
		want, wantErr := readAll(NewReaderOptions(mk(), WithConcurrency(1)))
		r := NewReaderOptions(mk(), WithConcurrency(3))
		got, gotErr := readAll(r)
		_ = r.Close()
		if !bytes.Equal(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("%s: parallel %d bytes, %v; serial %d bytes, %v", name, len(got), gotErr, len(want), wantErr)
		}
	}
	// A source that never makes progress is refused, as the serial decoder does.
	r := NewReaderOptions(&stalls{data: s[:100]}, WithConcurrency(2))
	if _, err := readAll(r); !errors.Is(err, io.ErrNoProgress) && err == nil {
		t.Fatalf("got %v", err)
	}
	// The probe: a short source is read serially, an error in it is the serial one.
	withKnobs(t, 1<<20, 4<<20)
	for name, src := range map[string]func() io.Reader{
		"short":     func() io.Reader { return bytes.NewReader(s[:5000]) },
		"error":     func() io.Reader { return thenFail(s[:5000], boom) },
		"no-progre": func() io.Reader { return &stalls{data: s[:5000]} },
	} {
		want, wantErr := readAll(NewReaderOptions(src(), WithConcurrency(1)))
		r := NewReaderOptions(src(), WithConcurrency(3))
		got, gotErr := readAll(r)
		if r.par != nil || !bytes.Equal(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("probe %s: %d bytes, %v; serial %d bytes, %v", name, len(got), gotErr, len(want), wantErr)
		}
	}
	// A source with sparse empty reads in the probe is read in full.
	flaky := &sparse{data: s[:300]}
	head := make([]byte, 300)
	if n, err := readFull(flaky, head); n != 300 || err != nil {
		t.Fatalf("readFull: %d, %v", n, err)
	}
}

// sparse alternates an empty read and a one-byte read.
type sparse struct {
	data []byte
	flip bool
}

func (s *sparse) Read(p []byte) (int, error) {
	s.flip = !s.flip
	if s.flip || len(s.data) == 0 {
		return 0, nil
	}
	p[0] = s.data[0]
	s.data = s.data[1:]
	return 1, nil
}

// TestParallelDecoderSegmentsAreBounded: a stream is cut into segments of at
// most parMaxSegment, even when no magic is in it; blocks longer than that are
// still decoded, by the serial decoder.
func TestParallelDecoderSegmentsAreBounded(t *testing.T) {
	withKnobs(t, 0, 3000)
	for _, d := range [][]byte{text(300000, 17), adversarial(1 << 18)["random"]} {
		s := encodeWith(t, d, 1, 1)
		for _, w := range []int{2, 4} {
			sameAsSerial(t, "small segments", s, w)
		}
	}
}

// writeFalseMagicBlock writes a VALID block whose selector bits spell the block
// magic: three identical tables and selectors 0, 0, 2, 2, ... chosen so that the
// unary codes are exactly the 48 bits of the magic. Selectors 0..2 are legal with
// three tables, and the tables are identical, so the block decodes to data. A
// scanner that trusts the magic cuts this block in two.
func writeFalseMagicBlock(t testing.TB, z *Writer, data []byte) uint32 {
	t.Helper()
	crc := crcUpdate(0, data)
	bwt, origPtr := z.sorter.transform(data)
	syms, used := moveToFrontInto(z.syms, bwt)
	z.syms = syms
	alpha := len(used) + 2
	freq := make([]int32, alpha)
	for _, s := range syms {
		freq[s]++
	}
	lengths := codeLengths(freq, alpha)
	codes := assignCodes(lengths)

	bw := z.bw
	bw.writeBits(48, blockMagic)
	bw.writeBits(32, uint64(crc))
	bw.writeZeroBit()
	bw.writeBits(24, uint64(origPtr))
	z.writeSymbolMap(used)
	bw.writeBits(3, 3)
	need := (len(syms) + 49) / 50
	// The magic, then a zero to end the unary code its last bit opened.
	selBits := (uint64(blockMagic) << 1) // 49 bits
	codesInMagic := 0
	for i := 48; i >= 0; i-- {
		if selBits>>uint(i)&1 == 0 {
			codesInMagic++
		}
	}
	if need < codesInMagic {
		t.Fatalf("need %d selectors, the magic takes %d", need, codesInMagic)
	}
	bw.writeBits(15, uint64(need))
	bw.writeBits(49, selBits)
	for range need - codesInMagic {
		bw.writeZeroBit()
	}
	for range 3 {
		z.writeLengths(lengths)
	}
	bw.writeSymbols(syms, lengths, codes)
	return crc
}

// noRuns is data with no two equal bytes in a row, so that the first run-length
// pass leaves it as it is and its CRC is the CRC of the block.
func noRuns(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 5))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.IntN(6))
		if i > 0 && b[i] == b[i-1] {
			b[i] = (b[i] + 1) % 6
		}
	}
	return b
}

func falseMagicStream(t testing.TB) (stream, plain []byte) {
	t.Helper()
	d1, d2 := noRuns(4000, 1), noRuns(3000, 2)
	var buf bytes.Buffer
	z, err := NewWriterOptions(io.Discard, WithLevel(9), WithConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	z.bw = newBitWriter(&buf)
	z.bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'9')
	crc1 := writeFalseMagicBlock(t, z, d1)
	crc2 := crcUpdate(0, d2)
	z.writeBlock(d2, crc2)
	z.bw.writeBits(48, finalMagic)
	z.bw.writeBits(32, uint64(combineCRC(combineCRC(0, crc1), crc2)))
	_ = z.bw.close()
	return buf.Bytes(), append(append([]byte{}, d1...), d2...)
}

// TestParallelDecoderSurvivesAFalseMagic: the magic inside a block's data is
// found by the scan and refused by the chain; the output is the right one.
func TestParallelDecoderSurvivesAFalseMagic(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	s, plain := falseMagicStream(t)
	got, err := readAll(NewReaderOptions(bytes.NewReader(s), WithConcurrency(1)))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the serial decoder: %d bytes, %v (want %d): the stream is not valid", len(got), err, len(plain))
	}
	for _, w := range []int{2, 3, 8} {
		r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(w))
		got, err := readAll(r)
		_ = r.Close()
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("workers %d: %d bytes, %v (want %d)", w, len(got), err, len(plain))
		}
	}
	// The same stream behind a valid one, so the fall back happens mid-stream, at a
	// bit position that is not a multiple of eight, and again after a stream
	// boundary; the Reader is reused.
	prefix := encodeWith(t, text(200000, 18), 1, 1)
	r := NewReaderOptions(bytes.NewReader(nil), WithConcurrency(2))
	for _, tc := range [][]byte{
		append(append([]byte{}, prefix...), s...),
		append(append(append([]byte{}, s...), prefix...), s...),
	} {
		want, wantErr := readAll(NewReaderOptions(bytes.NewReader(tc), WithConcurrency(1)))
		r.Reset(bytes.NewReader(tc))
		got, gotErr := readAll(r)
		if gotErr != nil || wantErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("behind a stream: %d bytes, %v; serial %d bytes, %v", len(got), gotErr, len(want), wantErr)
		}
	}
	_ = r.Close()
}

// TestParallelReaderReadSizes: whatever the size of the caller's buffer, even
// zero, the bytes are the same; a block that does not fit in the first two MiB a
// worker keeps is finished by the consumer.
func TestParallelReaderReadSizes(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	one := encodeWith(t, noRuns(100000, 3), 9, 1) // one block of exactly 100000 bytes
	r := NewReaderOptions(bytes.NewReader(one), WithConcurrency(2))
	p := make([]byte, 100000)
	if n, err := r.Read(p); n != 100000 || err != nil {
		t.Fatalf("Read: %d, %v", n, err)
	}
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Fatalf("Read(nil) at the end of a block: %d, %v", n, err)
	}
	if n, err := r.Read(p); n != 0 || err != io.EOF {
		t.Fatalf("Read at the end: %d, %v", n, err)
	}
	if n, err := r.Read(p); n != 0 || err != io.EOF {
		t.Fatalf("Read after the end: %d, %v", n, err)
	}
	// 40 MiB of zeros are ONE block, longer than a worker's buffer.
	zeros := make([]byte, 40<<20)
	z := encodeWith(t, zeros, 9, 2)
	r = NewReaderOptions(bytes.NewReader(z), WithConcurrency(2))
	n, err := io.Copy(io.Discard, r)
	if err != nil || n != int64(len(zeros)) {
		t.Fatalf("zeros: %d bytes, %v", n, err)
	}
	r = NewReaderOptions(bytes.NewReader(z), WithConcurrency(2))
	got, err := io.ReadAll(iotest.OneByteReader(io.LimitReader(r, 3<<20)))
	if err != nil || len(got) != 3<<20 {
		t.Fatalf("zeros, one byte at a time: %d bytes, %v", len(got), err)
	}
	_ = r.Close()
}

func TestParallelReaderOptions(t *testing.T) {
	prev := runtime.GOMAXPROCS(3)
	defer runtime.GOMAXPROCS(prev)
	withKnobs(t, 0, 4<<20)
	s := encodeWith(t, text(250000, 19), 1, 1)
	// The default reader and WithConcurrency(0) are parallel.
	for _, r := range []*Reader{NewReader(bytes.NewReader(s)), NewReaderOptions(bytes.NewReader(s), WithConcurrency(0))} {
		buf := make([]byte, 10)
		if _, err := r.Read(buf); err != nil || r.par == nil {
			t.Fatalf("default reader: %v, par=%v", err, r.par)
		}
		_ = r.Close()
	}
	// WithConcurrency(1) starts nothing, and a level option is ignored.
	r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(1), WithLevel(3))
	if _, err := r.Read(make([]byte, 10)); err != nil || r.par != nil || r.pipe != nil {
		t.Fatalf("serial reader: %v, par=%v", err, r.par)
	}
	// With one CPU, the default is serial.
	runtime.GOMAXPROCS(1)
	r = NewReader(bytes.NewReader(s))
	if _, err := r.Read(make([]byte, 10)); err != nil || r.par != nil || r.pipe != nil {
		t.Fatalf("GOMAXPROCS=1: %v, par=%v", err, r.par)
	}
}

func goroutinesSettleAt(t *testing.T, limit int) {
	t.Helper()
	for range 200 {
		runtime.GC()
		if runtime.NumGoroutine() <= limit {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%d goroutines, want at most %d: the pipeline leaked", runtime.NumGoroutine(), limit)
}

func TestParallelReaderCloseAndReset(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	s := encodeWith(t, text(900000, 20), 1, 1)
	plain := text(900000, 20)
	base := runtime.NumGoroutine()

	// Close before the first Read: nothing starts, Read fails.
	r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
	_ = r.Close()
	if _, err := r.Read(make([]byte, 5)); !errors.Is(err, ErrReaderClosed) {
		t.Fatalf("Read after Close: %v", err)
	}
	// Close in the middle.
	for range 5 {
		r = NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
		if _, err := io.ReadFull(r, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		_ = r.Close() // twice is fine
		if _, err := r.Read(make([]byte, 5)); !errors.Is(err, ErrReaderClosed) {
			t.Fatalf("Read after Close: %v", err)
		}
	}
	// Reset in the middle, then a whole stream.
	r = NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
	_, _ = io.ReadFull(r, make([]byte, 1000))
	r.Reset(bytes.NewReader(s))
	got, err := readAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("after Reset: %d bytes, %v", len(got), err)
	}
	// A Reader of the serial path can be closed too.
	r = NewReaderOptions(bytes.NewReader(s), WithConcurrency(1))
	_, _ = r.Read(make([]byte, 10))
	_ = r.Close()
	// Close after a fall back to the serial decoder.
	bad := append([]byte{}, s...)
	bad[len(bad)/2] ^= 0xff
	r = NewReaderOptions(bytes.NewReader(bad), WithConcurrency(3))
	_, _ = readAll(r)
	_ = r.Close()
	goroutinesSettleAt(t, base)

	// A Reader that is dropped without Close is cleaned up by the garbage collector.
	func() {
		r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
		_, _ = io.ReadFull(r, make([]byte, 1000))
	}()
	goroutinesSettleAt(t, base)
}

// ----------------------------------------------------------- unit: internals

func barePipeline() *pipeline {
	return &pipeline{
		out:    make(chan *seg),
		jobs:   make(chan *seg),
		free:   make(chan *pctx, 4),
		stop:   make(chan struct{}),
		skipc:  make(chan struct{}),
		maxSeg: 1 << 20,

		splitDone: make(chan struct{}),
	}
}

func TestParallelSendStops(t *testing.T) {
	pl := barePipeline()
	close(pl.stop)
	if pl.send(&seg{kind: segBlock}) {
		t.Fatal("a block was sent to a stopped pipeline (jobs)")
	}
	if pl.send(&seg{kind: segPre}) {
		t.Fatal("a segment was sent to a stopped pipeline (out)")
	}
}

func TestParallelWorkerStops(t *testing.T) {
	// Stopped while waiting for a context.
	pl := barePipeline()
	close(pl.stop)
	pl.worker()
	// Stopped while waiting for a job.
	pl = barePipeline()
	pl.free <- nil
	close(pl.stop)
	pl.worker()
	// The jobs are over.
	pl = barePipeline()
	pl.free <- nil
	close(pl.jobs)
	pl.worker()
	// The consumer gave up: the job is acknowledged, not decoded.
	pl = barePipeline()
	pl.jobs = make(chan *seg, 1)
	s := &seg{kind: segBlock, done: make(chan struct{})}
	pl.jobs <- s
	close(pl.jobs)
	close(pl.skipc)
	pl.worker()
	select {
	case <-s.done:
	default:
		t.Fatal("a skipped job was not acknowledged")
	}
	if s.ok {
		t.Fatal("a skipped job was decoded")
	}
}

func TestParallelSplitStops(t *testing.T) {
	// The first magic is found, and the pipeline is stopped.
	pl := barePipeline()
	close(pl.stop)
	head := append([]byte("BZh9"), 0x31, 0x41, 0x59, 0x26, 0x53, 0x59, 0, 0, 0, 0)
	pl.split(bytes.NewReader(nil), head)
	// A stretch without a magic is longer than the bound.
	pl = barePipeline()
	pl.maxSeg = 10
	close(pl.stop)
	pl.split(bytes.NewReader(nil), make([]byte, 20))
}

func TestParallelAdvanceOnAClosedPipeline(t *testing.T) {
	pl := barePipeline()
	close(pl.out)
	r := NewReaderOptions(bytes.NewReader(nil), WithConcurrency(2))
	r.try = false
	r.par = &parState{pl: pl}
	r.pipe = pl
	_, err := r.Read(make([]byte, 5))
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("got %v", err)
	}
}

func TestParallelSegReader(t *testing.T) {
	pl := barePipeline()
	pl.out = make(chan *seg, 4)
	pl.out <- &seg{buf: []byte("abcX"), n: 3}
	pl.out <- &seg{}
	pl.out <- &seg{buf: []byte("de"), n: 2, last: true, err: io.EOF}
	close(pl.out)
	r := &segReader{pieces: [][]byte{[]byte("01")}, pl: pl}
	got, err := io.ReadAll(iotest.OneByteReader(r))
	if err != nil || string(got) != "01abcde" {
		t.Fatalf("got %q, %v", got, err)
	}
	if n, err := r.Read(make([]byte, 4)); n != 0 || err != io.EOF {
		t.Fatalf("after the end: %d, %v", n, err)
	}
	// Bytes of a piece larger than the caller's buffer.
	r = &segReader{pieces: [][]byte{[]byte("hello")}, pl: pl}
	p := make([]byte, 2)
	if n, _ := r.Read(p); n != 2 || string(p) != "he" {
		t.Fatalf("partial read: %d %q", n, p)
	}
}

func TestParallelBitsAt(t *testing.T) {
	b := []byte{0b10110010, 0b01011100}
	for _, tc := range []struct {
		bit, n int
		want   uint32
	}{{0, 8, 0xb2}, {3, 7, 0b1001001}, {8, 8, 0x5c}, {5, 6, 0b010010}, {0, 0, 0}} {
		if got := bitsAt(b, tc.bit, tc.n); got != tc.want {
			t.Errorf("bitsAt(%d,%d) = %b, want %b", tc.bit, tc.n, got, tc.want)
		}
	}
}

func TestParallelValidHeader(t *testing.T) {
	for h, want := range map[string]bool{
		"BZh1": true, "BZh9": true, "BZh0": false, "BZh:": false, "BZx9": false,
		"BXh9": false, "Bxh9": false, "BZh": false, "": false,
	} {
		if validHeader([]byte(h)) != want {
			t.Errorf("validHeader(%q) = %v", h, !want)
		}
	}
}

// ------------------------------------------------------------------- bombs

// onesFrom is an endless run of 0xFF bytes that counts what it gave.
type onesFrom struct {
	taken atomic.Int64
	limit int64
}

func (s *onesFrom) Read(p []byte) (int, error) {
	if s.taken.Load() >= s.limit {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), s.limit-s.taken.Load()))
	for i := range n {
		p[i] = 0xff
	}
	s.taken.Add(int64(n))
	return n, nil
}

// TestParallelDecoderRefusesAnEndlessRunWithoutMagics: a stream that never has a
// block magic is refused after a bounded read-ahead, not buffered. The splitter
// is bounded by the segment cap and the queue, whatever the source offers.
func TestParallelDecoderRefusesAnEndlessRunWithoutMagics(t *testing.T) {
	withKnobs(t, 0, 1<<20)
	const workers = 3
	src := &onesFrom{limit: 1 << 30}
	r := NewReaderOptions(io.MultiReader(bytes.NewReader([]byte("BZh9")), src), WithConcurrency(workers))
	_, err := readAll(r)
	var se StructuralError
	if !errors.As(err, &se) {
		t.Fatalf("got %v, want a structural error", err)
	}
	// The queue holds 2*workers+2 segments, plus the one being cut, plus the two
	// the consumer examines, each at most parMaxSegment (+ a read) long.
	bound := int64(2*workers+6) * (1<<20 + splitChunk)
	time.Sleep(50 * time.Millisecond) // let the splitter come to rest at the full queue
	if got := src.taken.Load(); got > bound {
		t.Fatalf("%d bytes of a %d byte endless run were read; the bound is %d", got, src.limit, bound)
	}
	_ = r.Close()
}

// TestParallelDecoderBombIsStreamed: a stream that decodes to far more than it is
// is streamed through a bounded number of contexts.
func TestParallelDecoderBombIsStreamed(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes 192 MiB")
	}
	withKnobs(t, 0, 4<<20)
	z := encodeWith(t, make([]byte, 192<<20), 9, 4)
	if len(z) > 1<<20 {
		t.Fatalf("the bomb is %d bytes", len(z))
	}
	// The soft limit makes the collector work for it; the bound below is the
	// pipeline's footprint (README formula, 2 workers: about 30 MiB) with room.
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(128 << 20))
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapInuse
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var s runtime.MemStats
			runtime.ReadMemStats(&s)
			for old := peak.Load(); s.HeapInuse > old && !peak.CompareAndSwap(old, s.HeapInuse); old = peak.Load() {
			}
			select {
			case <-time.After(5 * time.Millisecond):
			case <-t.Context().Done():
				return
			}
			if peak.Load() == 1 {
				return
			}
		}
	}()
	r := NewReaderOptions(bytes.NewReader(z), WithConcurrency(2))
	n, err := io.Copy(io.Discard, r)
	peak.Store(peak.Load()) // keep the compiler honest
	if err != nil || n != 192<<20 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	_ = r.Close()
	if grown := int64(peak.Load()) - int64(base); grown > 64<<20 {
		t.Fatalf("the heap grew by %d MiB to decode a 192 MiB stream: it is not streamed", grown>>20)
	}
}

// ---------------------------------------------------------------- fuzzing

// FuzzParallelDecode: on any input, in any configuration, the parallel decoder
// and the serial one agree on the bytes and on the error. The parallel decoder
// is only an accelerator: this is the oracle that says it never changes an answer.
func FuzzParallelDecode(f *testing.F) {
	plain := text(120000, 21)
	s := encodeWith(f, plain, 1, 1)
	fs, _ := falseMagicStream(f)
	f.Add(fs, uint8(2))
	f.Add(s, uint8(0))
	f.Add(s[:len(s)/2], uint8(1))
	f.Add(append(append([]byte{}, s...), s...), uint8(2))
	f.Add(encodeWith(f, nil, 9, 1), uint8(3))
	f.Add([]byte("BZh9"), uint8(4))
	f.Add([]byte("BZh91AY&SY"), uint8(5))
	f.Fuzz(func(t *testing.T, data []byte, cfg uint8) {
		maxSeg := 4 << 20
		if cfg&1 == 1 {
			maxSeg = 30 + int(cfg)
		}
		withKnobs(t, 0, maxSeg)
		workers := 2 + int(cfg>>1)%7
		want, wantErr := readAll(NewReaderOptions(bytes.NewReader(data), WithConcurrency(1)))
		r := NewReaderOptions(bytes.NewReader(data), WithConcurrency(workers))
		got, gotErr := readAll(r)
		_ = r.Close()
		if !bytes.Equal(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("workers %d, max segment %d: parallel %d bytes, %v; serial %d bytes, %v",
				workers, maxSeg, len(got), gotErr, len(want), wantErr)
		}
	})
}
