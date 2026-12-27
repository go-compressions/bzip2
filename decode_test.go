// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// sink discards what it is given and, unlike io.Discard, has no ReadFrom and no
// pooled buffer.
type sink struct{}

func (sink) Write(p []byte) (int, error) { return len(p), nil }

// drain reads r to its end or to limit bytes, whichever is first.
func drain(r io.Reader, limit int64) (out []byte, err error, capped bool) {
	out, err = io.ReadAll(io.LimitReader(r, limit))
	if err == nil && int64(len(out)) == limit {
		capped = true
	}
	return out, err, capped
}

// referenceDecode asks bzip2(1) to decode, for the one input class where the
// standard library is the one that is wrong. ok is false when there is no tool.
func referenceDecode(stream []byte) (out []byte, err error, ok bool) {
	if _, e := exec.LookPath("bzip2"); e != nil {
		return nil, nil, false
	}
	cmd := exec.Command("bzip2", "-dc")
	cmd.Stdin = bytes.NewReader(stream)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err = cmd.Run()
	return stdout.Bytes(), err, true
}

func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

const diffLimit = 16 << 20

// agree decodes stream with the standard library and with this package.
//
// What it checks, exactly: when both succeed, the bytes are equal; when both
// fail, nothing more (neither the bytes delivered before the error nor its text
// is compared); when only one fails, or the bytes differ, plainDecode arbitrates
// and this package must give the bytes IT gives. When one decoder hits diffLimit
// only the common prefix is compared.
//
// There is one intended difference. After a run's count byte of ZERO the
// standard library keeps counting the repeated byte, so a count of 0 followed
// by the same byte again is read as a continuing run; bzip2 itself starts a
// fresh run after EVERY count byte.
//
// The verdict must be the same on every machine, so it never rests on bzip2(1)
// being there: the program can only add a failure.
func agree(t testing.TB, name string, stream []byte) {
	t.Helper()
	want, werr, wcap := drain(stdbzip2.NewReader(bytes.NewReader(stream)), diffLimit)
	got, gerr, gcap := drain(NewReader(bytes.NewReader(stream)), diffLimit)
	if wcap || gcap {
		// Only the common prefix is comparable.
		if n := min(len(got), len(want)); !bytes.Equal(want[:n], got[:n]) {
			t.Fatalf("%s: outputs differ within the first %d bytes", name, n)
		}
		return
	}
	if werr != nil && gerr != nil {
		// On an error the output is whatever was delivered first, which for a
		// damaged stream is a matter of how far each decoder read ahead; only
		// the verdict is compared, and not even its wording: the standard
		// library keeps decoding a truncated block from zero bits and reports
		// the checksum it then fails, where this package reports the end of the
		// input. (A stream that succeeds must be equal.)
		return
	}
	if werr == nil && gerr == nil && bytes.Equal(want, got) {
		return
	}
	if err := arbitrate(stream, got, gerr); err != nil {
		t.Fatalf("%s: stdlib gave %d bytes, err %q; this package gave %d bytes, err %q: it %v",
			name, len(want), errText(werr), len(got), errText(gerr), err)
	}
	// bzip2(1) is a further witness where it is installed. Only what it reads
	// counts: it refuses a Huffman code with a superfluous level (lengths that
	// leave the code incomplete), which the standard library and this package read.
	if rout, rerr, ok := referenceDecode(stream); ok && rerr == nil && !bytes.Equal(rout, got) {
		t.Fatalf("%s: bzip2(1) gave %d bytes, this package %d others", name, len(rout), len(got))
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	for _, c := range corpus {
		for _, level := range []int{1, 9} {
			t.Run(fmt.Sprintf("%s/%d", c.name, level), func(t *testing.T) {
				stream := compressed(t, c.data, level)
				got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, c.data) {
					t.Fatalf("round trip differs: %d bytes back, %d in", len(got), len(c.data))
				}
			})
		}
	}
}

// TestDecodeWhatTheToolWrote checks the other direction against bzip2(1).
func TestDecodeWhatTheToolWrote(t *testing.T) {
	if _, err := exec.LookPath("bzip2"); err != nil {
		t.Skip("no bzip2 on PATH")
	}
	for _, c := range corpus {
		for _, level := range []string{"-1", "-9"} {
			cmd := exec.Command("bzip2", level, "-c")
			cmd.Stdin = bytes.NewReader(c.data)
			stream, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
			if err != nil || !bytes.Equal(got, c.data) {
				t.Fatalf("%s %s: %d bytes, err %v", c.name, level, len(got), err)
			}
		}
	}
}

// skewed has a Huffman code longer than lutBits: byte i occurs about 2^(i/2)
// times, so the rare symbols get long codes.
func skewed() []byte {
	var b []byte
	x := uint32(1)
	for i := range 44 {
		n := 1 << (i / 3)
		for range n {
			x = x*1664525 + 1013904223
			b = append(b, byte(i*3+int(x>>30)%2))
		}
	}
	// A shuffle keeps the block from being a run.
	for i := len(b) - 1; i > 0; i-- {
		x = x*1664525 + 1013904223
		j := int(x>>8) % (i + 1)
		b[i], b[j] = b[j], b[i]
	}
	return b[:min(len(b), 30000)]
}

// damaged streams: every prefix and every single-bit flip of a few small
// streams must be treated exactly as the standard library treats them.
func TestDecodeAgreesOnDamage(t *testing.T) {
	inputs := [][]byte{
		[]byte("the quick brown fox jumps over the lazy dog, and then does it again"),
		bytes.Repeat([]byte("a"), 1000),
		[]byte("abababababab"),
		allBytes(),
		skewed(),
	}
	for k, in := range inputs {
		stream := compressed(t, in, 1)
		t.Run(fmt.Sprint(k), func(t *testing.T) {
			for n := range len(stream) {
				agree(t, fmt.Sprintf("prefix %d", n), stream[:n])
			}
			if len(stream) > 600 {
				return // the flips of a long stream are the fuzzer's job
			}
			for i := range len(stream) * 8 {
				b := bytes.Clone(stream)
				b[i/8] ^= 0x80 >> (i % 8)
				agree(t, fmt.Sprintf("flip %d", i), b)
			}
		})
	}
}

// TestDecodeLongCodes is the slow path of the Huffman decoder, through a stream
// whose codes are longer than the lookup table, cut at every byte.
func TestDecodeLongCodes(t *testing.T) {
	in := skewed()
	stream := compressed(t, in, 1)
	got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if err != nil || !bytes.Equal(got, in) {
		t.Fatalf("round trip: %d bytes, err %v", len(got), err)
	}
	for n := 0; n < len(stream); n += 7 {
		agree(t, fmt.Sprint("prefix ", n), stream[:n])
	}
	for n := len(stream) - 40; n < len(stream); n++ {
		agree(t, fmt.Sprint("prefix ", n), stream[:n])
	}
}

// craft builds a one-block stream from the data as it is BEFORE the BWT (so
// with its run-length coding already applied), whose block CRC is the CRC of
// want. tweak may replace the code lengths written in the header, but not the
// ones the symbols are coded with.
func craft(raw, want []byte, tweak func([]uint8) []uint8) []byte {
	bwt, _ := transform(raw)
	syms, used := moveToFront(bwt)
	alphaSize := len(used) + 2
	freq := make([]int32, alphaSize)
	for _, s := range syms {
		freq[s]++
	}
	lengths := codeLengths(freq, alphaSize)
	hdr := lengths
	if tweak != nil {
		hdr = tweak(slicesClone(lengths))
	}
	return craftCoded(raw, want, hdr, lengths, assignCodes(lengths))
}

// craftCoded is craft with the code given: the block header declares the lengths
// hdr, and symbol s is written as the low lengths[s] bits of codes[s].
func craftCoded(raw, want []byte, hdr, lengths []uint8, codes []uint32) []byte {
	var buf bytes.Buffer
	bw := newBitWriter(&buf)
	bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'1')
	bwt, origPtr := transform(raw)
	syms, used := moveToFront(bwt)
	crc := byteCRC(want)

	z := &Writer{bw: bw}
	bw.writeBits(48, blockMagic)
	bw.writeBits(32, uint64(crc))
	bw.writeZeroBit()
	bw.writeBits(24, uint64(origPtr))
	z.writeSymbolMap(used)
	bw.writeBits(3, 2)
	numSelectors := (len(syms) + 49) / 50
	bw.writeBits(15, uint64(numSelectors))
	for range numSelectors {
		bw.writeZeroBit()
	}
	for range 2 {
		z.writeLengths(hdr)
	}
	bw.writeSymbols(syms, lengths, codes)
	bw.writeBits(48, finalMagic)
	bw.writeBits(32, uint64(combineCRC(0, crc)))
	_ = bw.close()
	return buf.Bytes()
}

// byteCRC is the definition: one table lookup per byte.
func byteCRC(b []byte) uint32 {
	crc := ^uint32(0)
	for _, v := range b {
		crc = crcTable[byte(crc>>24)^v] ^ crc<<8
	}
	return ^crc
}

// craftSyms builds a level-1 stream with one block over the byte values 'a' and
// 'b' (so the alphabet is RUNA, RUNB, one move-to-front index and the end of
// block) whose symbols are exactly syms, whatever they mean.
func craftSyms(syms []uint16, numSel int) []byte {
	var buf bytes.Buffer
	bw := newBitWriter(&buf)
	bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'1')
	bw.writeBits(48, blockMagic)
	bw.writeBits(32, 0)
	bw.writeZeroBit()
	bw.writeBits(24, 0)
	z := &Writer{bw: bw}
	z.writeSymbolMap([]byte("ab"))
	bw.writeBits(3, 2)
	bw.writeBits(15, uint64(numSel))
	for range numSel {
		bw.writeZeroBit()
	}
	lengths := []uint8{2, 2, 2, 2}
	z.writeLengths(lengths)
	z.writeLengths(lengths)
	bw.writeSymbols(syms, lengths, assignCodes(lengths))
	_ = bw.close()
	return buf.Bytes()
}

func TestSymbolStreamsThatBreakTheBlockLimits(t *testing.T) {
	const runb, mtf1, eob = 1, 2, 3
	many := make([]uint16, 100001)
	for i := range many {
		many[i] = mtf1
	}
	cases := []struct {
		name string
		syms []uint16
		sels int
		want string
	}{
		{"no selectors", []uint16{eob}, 0, "no tree selectors given"},
		{"repeat too large", append(slices.Repeat([]uint16{runb}, 21), eob), 1, "repeat count too large"},
		{"repeat past the end", append(slices.Repeat([]uint16{runb}, 17), eob), 1, "repeats past end of block"},
		{"more than a block", append(many, eob), 2001, "data exceeds block size"},
		{"selectors run out", slices.Repeat([]uint16{mtf1}, 60), 1, "insufficient selector indices"},
		{"empty block", []uint16{eob}, 1, "origPtr out of bounds"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stream := craftSyms(c.syms, c.sels)
			agree(t, c.name, stream)
			_, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// TestABlockWithNoSymbolsInUseIsRefusedAsSuch: with an empty symbol map the
// rest of the block is well formed (an alphabet of RUNA, RUNB... two lengths of
// 1, one selector, a lone end of block), so only the map itself can be blamed.
func TestABlockWithNoSymbolsInUseIsRefusedAsSuch(t *testing.T) {
	var buf bytes.Buffer
	bw := newBitWriter(&buf)
	bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'1')
	bw.writeBits(48, blockMagic)
	bw.writeBits(32, 0)
	bw.writeZeroBit()
	bw.writeBits(24, 0)
	z := &Writer{bw: bw}
	z.writeSymbolMap(nil)
	bw.writeBits(3, 2)
	bw.writeBits(15, 1)
	bw.writeZeroBit()
	lengths := []uint8{1, 1}
	z.writeLengths(lengths)
	z.writeLengths(lengths)
	bw.writeSymbols([]uint16{1}, lengths, assignCodes(lengths))
	_ = bw.close()
	stream := buf.Bytes()
	agree(t, "no symbols", stream)
	_, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if err == nil || !strings.Contains(err.Error(), "no symbols in input") {
		t.Fatalf("got %v, want %q", err, "no symbols in input")
	}
}

func slicesClone(b []uint8) []uint8 { return append([]uint8(nil), b...) }

// TestACountOfZeroEndsTheRun is the one place the standard library is wrong:
// "AAAA" and a count of 0 is a finished run, and the next A starts a new one,
// so AAAA 0 AAAA 0 is eight A's. bzip2(1) agrees with this package.
func TestACountOfZeroEndsTheRun(t *testing.T) {
	want := bytes.Repeat([]byte("A"), 8)
	stream := zeroCountStream()
	got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %q, err %v", got, err)
	}
	if rout, rerr, ok := referenceDecode(stream); ok && (rerr != nil || !bytes.Equal(rout, want)) {
		t.Fatalf("the reference disagrees with the test: %q, %v", rout, rerr)
	}
}

// zeroCountStream is the stream of eight A's written as AAAA, a count of 0,
// AAAA, a count of 0.
func zeroCountStream() []byte {
	return craft([]byte("AAAA\x00AAAA\x00"), bytes.Repeat([]byte("A"), 8), nil)
}

// endlessOnes is a source of 0xFF bytes that counts what was taken from it and
// gives up after limit bytes, so that a decoder that does not stop ends the
// test instead of running on.
type endlessOnes struct {
	taken, limit int
}

func (s *endlessOnes) Read(p []byte) (int, error) {
	if s.taken >= s.limit {
		return 0, io.ErrUnexpectedEOF
	}
	n := min(len(p), s.limit-s.taken)
	for i := range p[:n] {
		p[i] = 0xff
	}
	s.taken += n
	return n, nil
}

// TestAnEndlessRunOfSelectorBitsIsRefusedEarly: a selector is an index in unary,
// so a header that is followed by nothing but one bits must be refused at the
// sixth one bit at the latest (the most trees there can be), not after the
// whole input (where the count of ones would also wrap
// on a 32-bit int).
func TestAnEndlessRunOfSelectorBitsIsRefusedEarly(t *testing.T) {
	var buf bytes.Buffer
	bw := newBitWriter(&buf)
	bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'1')
	bw.writeBits(48, blockMagic)
	bw.writeBits(32, 0)
	bw.writeZeroBit()
	bw.writeBits(24, 0)
	z := &Writer{bw: bw}
	z.writeSymbolMap([]byte("ab"))
	bw.writeBits(3, 2)
	bw.writeBits(15, 1)
	// Fill the byte with ones: the rest of the stream is ones too.
	bw.writeBits(8-bw.n%8, 0xff)
	if bw.n != 0 {
		t.Fatalf("%d bits pending: the header is not byte aligned", bw.n)
	}
	_ = bw.close()
	src := &endlessOnes{limit: 64 << 20}
	// Serial: the parallel reader reads ahead by design (see the parallel tests).
	r := NewReaderOptions(io.MultiReader(&buf, src), WithConcurrency(1))
	_, err := io.ReadAll(r)
	var se StructuralError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "tree index too large") {
		t.Fatalf("got %v, want the tree index refused", err)
	}
	if src.taken > 2*inBufSize {
		t.Fatalf("%d bytes of the endless run were read before the refusal", src.taken)
	}
}

// TestASelectorIndexIsRefusedAtTheNumberOfTrees: with two trees, the unary
// selector 10 (index 1) is the last one in range and 110 (index 2) is the first
// one out of range.
func TestASelectorIndexIsRefusedAtTheNumberOfTrees(t *testing.T) {
	for _, tc := range []struct {
		ones    uint
		refused bool
	}{{0, false}, {1, false}, {2, true}, {3, true}} {
		var buf bytes.Buffer
		bw := newBitWriter(&buf)
		bw.writeBits(32, 'B'<<24|'Z'<<16|'h'<<8|'1')
		bw.writeBits(48, blockMagic)
		bw.writeBits(32, 0)
		bw.writeZeroBit()
		bw.writeBits(24, 0)
		z := &Writer{bw: bw}
		z.writeSymbolMap([]byte("ab"))
		bw.writeBits(3, 2)
		bw.writeBits(15, 1)
		for range tc.ones {
			bw.writeBits(1, 1)
		}
		bw.writeZeroBit()
		for range 8 {
			bw.writeBits(8, 0)
		}
		_ = bw.close()
		_, err := io.ReadAll(NewReader(&buf))
		got := err != nil && strings.Contains(err.Error(), "tree index too large")
		if got != tc.refused {
			t.Errorf("%d one bits: err %v, tree index refused = %v, want %v", tc.ones, err, got, tc.refused)
		}
	}
}

// TestAReaderNeedsNoConstructor: the zero value works once it has been Reset.
func TestAReaderNeedsNoConstructor(t *testing.T) {
	in := []byte("the zero value")
	var z Reader
	z.Reset(bytes.NewReader(compressed(t, in, 1)))
	got, err := io.ReadAll(&z)
	if err != nil || !bytes.Equal(got, in) {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestAllocationsPerStream measures what the README quotes: allocations to
// decode one stream through a fresh Reader and through a Reader that is Reset.
// The source is one bytes.Reader reset between runs, so its allocation (one per
// stream if made each time, as the benchmark does) is not counted: these are the
// decoder's own.
//
// Both figures are the SERIAL decoder's. AllocsPerRun sets GOMAXPROCS to 1 while
// it counts, and the default concurrency is read from GOMAXPROCS, so NewReader is
// serial here whatever the machine; on several cores a Reader allocates for each
// stream, reused or not, and this test does not see it. The reused Reader asks
// for one core by name. The fresh one does not, because NewReaderOptions costs
// one allocation of its own (the config it hands to the options), which is not
// the decoder's.
//
// Main CI once read 1 allocation for a reused Reader on macOS arm64 (want 0)
// although the same commit read 0 everywhere else, and the CAUSE IS UNKNOWN: it
// was never reproduced (300 runs of an earlier version of this test at GOGC=1,
// and 500 of this one, all on linux/amd64, read 0). AllocsPerRun counts
// every malloc of the process, so something outside the decoder may have run in
// the window, but nothing says what. The measurement is therefore only
// hardened, not fixed: a private sink and buffer, the collector off with a full
// collection before each attempt, and the minimum of several attempts (an
// allocation of the decoder's own happens on every run, so it is in the
// minimum; an intermittent one is not). If the flake returns, this comment is
// the place to record what was found. CI no longer has a macOS lane, so the
// platform where it was seen is covered only by a manual run on a Mac, which
// nothing enforces.
//
// Fresh-Reader bound (freshBound, in race_off_test.go and race_on_test.go): 4
// allocations without the race detector, 5 with it; the split is the detector,
// not the platform (CI runs -race and reads 5 on every platform, a plain run
// reads 4). Each mode is held to what it measures, so one new allocation fails
// either.
func TestAllocationsPerStream(t *testing.T) {
	stream := compressed(t, pattern(200000), 1)
	src := bytes.NewReader(stream)
	buf := make([]byte, 32<<10)
	drainTo := func(z io.Reader) {
		if _, err := io.CopyBuffer(sink{}, z, buf); err != nil {
			t.Fatal(err)
		}
	}
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	least := func(f func()) float64 {
		best := -1.0
		for range 5 {
			runtime.GC()
			if n := testing.AllocsPerRun(5, f); best < 0 || n < best {
				best = n
			}
		}
		return best
	}
	fresh := least(func() {
		src.Reset(stream)
		drainTo(NewReader(src))
	})
	z := NewReaderOptions(src, WithConcurrency(1))
	reused := least(func() {
		src.Reset(stream)
		z.Reset(src)
		drainTo(z)
	})
	t.Logf("fresh Reader: %v allocations per stream, reused Reader: %v", fresh, reused)
	if fresh > freshBound || reused > 0 {
		t.Fatalf("%v allocations with a fresh Reader (want at most %d), %v with a reused one (want 0)", fresh, freshBound, reused)
	}
}

func TestRunsAcrossSmallReads(t *testing.T) {
	in := append(bytes.Repeat([]byte("z"), 600), []byte("tail")...)
	stream := compressed(t, in, 1)
	if err := iotest.TestReader(NewReader(bytes.NewReader(stream)), in); err != nil {
		t.Fatal(err)
	}
	if err := iotest.TestReader(NewReader(iotest.OneByteReader(bytes.NewReader(stream))), in); err != nil {
		t.Fatal(err)
	}
}

func TestEqualCodesAreRefused(t *testing.T) {
	// Every length 1: an oversubscribed code, whose codes collide.
	stream := craft([]byte("hello, hello"), []byte("hello, hello"), func(l []uint8) []uint8 {
		for i := range l {
			l[i] = 1
		}
		return l
	})
	agree(t, "oversubscribed", stream)
	_, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if err == nil || !strings.Contains(err.Error(), "equal symbols in Huffman tree") {
		t.Fatalf("got %v", err)
	}
	var se StructuralError
	if !errors.As(err, &se) {
		t.Fatalf("%T is not a StructuralError", err)
	}
}

func TestAnIncompleteCodeIsDecodedLikeTheStandardLibrary(t *testing.T) {
	// Longer lengths leave part of the code space unused; both decoders read
	// the same thing out of it, if only garbage.
	stream := craft([]byte("incomplete code space"), []byte("incomplete code space"), func(l []uint8) []uint8 {
		for i := range l {
			l[i] += 2
		}
		return l
	})
	agree(t, "incomplete", stream)
}

func TestConcatenatedStreamsAndTails(t *testing.T) {
	a := compressed(t, []byte("first stream "), 3)
	b := compressed(t, []byte("second stream"), 9)
	both := append(bytes.Clone(a), b...)
	got, err := io.ReadAll(NewReader(bytes.NewReader(both)))
	if err != nil || string(got) != "first stream second stream" {
		t.Fatalf("got %q, err %v", got, err)
	}
	agree(t, "concatenated", both)
	agree(t, "a", a)
	agree(t, "garbage after", append(bytes.Clone(a), 'X', 'Y', 'Z'))
	agree(t, "one byte after", append(bytes.Clone(a), 'B'))
	agree(t, "empty", nil)
	agree(t, "just BZ", []byte("BZ"))
	agree(t, "not huffman", []byte("BZx9"))
	agree(t, "bad level", []byte("BZh0"))
	agree(t, "bad magic", []byte("XXh9"))
}

func TestReaderReset(t *testing.T) {
	z := NewReader(bytes.NewReader(compressed(t, []byte("one"), 9)))
	if got, err := io.ReadAll(z); err != nil || string(got) != "one" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := z.Read(make([]byte, 4)); err != io.EOF {
		t.Fatalf("after the end: %v", err)
	}
	z.Reset(bytes.NewReader(compressed(t, []byte("two"), 1)))
	if got, err := io.ReadAll(z); err != nil || string(got) != "two" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestReadWithAnEmptyBuffer(t *testing.T) {
	z := NewReader(bytes.NewReader(compressed(t, []byte("data"), 9)))
	if n, err := z.Read(nil); n != 0 || err != nil {
		t.Fatalf("Read(nil) = %d, %v", n, err)
	}
	got, _ := io.ReadAll(z)
	if string(got) != "data" {
		t.Fatalf("got %q", got)
	}
}

type stuck struct{}

func (stuck) Read([]byte) (int, error) { return 0, nil }

func TestASourceThatNeverProgressesIsAnError(t *testing.T) {
	_, err := io.ReadAll(NewReader(stuck{}))
	if !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("got %v", err)
	}
}

type brokenAfter struct {
	r   io.Reader
	err error
}

func (b *brokenAfter) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		return n, b.err
	}
	return n, err
}

func TestASourceErrorIsReportedAsIsAtEveryPlace(t *testing.T) {
	boom := errors.New("boom")
	stream := compressed(t, []byte("hello hello hello"), 1)
	for n := 0; n <= len(stream); n++ {
		z := NewReader(&brokenAfter{bytes.NewReader(stream[:n]), boom})
		_, err := io.ReadAll(z)
		z2 := stdbzip2.NewReader(&brokenAfter{bytes.NewReader(stream[:n]), boom})
		_, err2 := io.ReadAll(z2)
		if errText(err) != errText(err2) {
			t.Fatalf("cut at %d: %v, the standard library says %v", n, err, err2)
		}
	}
}

func TestBlockChecksumMismatchIsReportedAfterTheData(t *testing.T) {
	stream := craft([]byte("abc"), []byte("abd"), nil) // CRC of the wrong data
	agree(t, "bad block crc", stream)
	got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if string(got) != "abc" || err == nil || !strings.Contains(err.Error(), "block checksum mismatch") {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestStreamChecksumMismatchIsReported: every block is good, the CRC that
// combines them is not.
func TestStreamChecksumMismatchIsReported(t *testing.T) {
	stream := craft([]byte("abc"), []byte("abc"), nil)
	good, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if string(good) != "abc" || err != nil {
		t.Fatalf("the unmodified stream gave %q, %v", good, err)
	}
	// The last 32 bits before the padding are the stream CRC, so the third byte
	// from the end lies wholly inside them whatever the padding is.
	bad := bytes.Clone(stream)
	bad[len(bad)-3] ^= 0x10
	agree(t, "bad stream crc", bad)
	got, err := io.ReadAll(NewReader(bytes.NewReader(bad)))
	if string(got) != "abc" || err == nil || !strings.Contains(err.Error(), "file checksum mismatch") {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestAnErrorIsSticky: once Read has failed it returns the same error and no
// data, however often it is called.
func TestAnErrorIsSticky(t *testing.T) {
	stream := craft([]byte("abc"), []byte("abd"), nil)
	z := NewReader(bytes.NewReader(stream))
	_, first := io.ReadAll(z)
	if first == nil {
		t.Fatal("no error")
	}
	buf := make([]byte, 8)
	for range 3 {
		if n, err := z.Read(buf); n != 0 || err != first {
			t.Fatalf("Read after the error gave %d, %v; want 0, %v", n, err, first)
		}
	}
}

// TestTheCompressionLevelIsChecked: '1' to '9' are levels, the bytes on either
// side are not.
func TestTheCompressionLevelIsChecked(t *testing.T) {
	stream := craft([]byte("abc"), []byte("abc"), nil)
	for _, level := range []byte{'0', '1', '9', ':'} {
		s := bytes.Clone(stream)
		s[3] = level
		_, err := io.ReadAll(NewReader(bytes.NewReader(s)))
		bad := level == '0' || level == ':'
		if bad != (err != nil && strings.Contains(err.Error(), "invalid compression level")) {
			t.Fatalf("level %q: %v", level, err)
		}
		if !bad && err != nil {
			t.Fatalf("level %q: %v", level, err)
		}
	}
}

// TestCodeLengthsOutOfRangeAreRefused: a code length is 1 to 20; 0 and 21 are
// walked to by the delta coding and refused.
func TestCodeLengthsOutOfRangeAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first uint8
		bad   bool
	}{{"zero", 0, true}, {"one", 1, false}, {"twenty", 20, false}, {"twenty one", 21, true}} {
		// Only the header is changed, so the symbols are decoded with other
		// lengths: the stream may fail further on, but never with this error
		// unless the length is out of range.
		stream := craft([]byte("abcabc"), []byte("abcabc"), func(l []uint8) []uint8 {
			l[0] = tc.first
			return l
		})
		_, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
		got := err != nil && strings.Contains(err.Error(), "Huffman length out of range")
		if got != tc.bad {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

func TestSliceBy8MatchesTheByteWiseCRC(t *testing.T) {
	data := pattern(1000)
	for n := range 40 {
		for _, start := range []int{0, 3} {
			s := data[start : start+n*5]
			if crcUpdate(0, s) != byteCRC(s) {
				t.Fatalf("length %d", len(s))
			}
		}
	}
	// and what it is for: the reflected table is not the same function.
	if crc32.ChecksumIEEE(data) == crcUpdate(0, data) {
		t.Fatal("the unreflected CRC equals the reflected one")
	}
}

func TestFillByteIsTheSameAsALoop(t *testing.T) {
	for _, n := range []int{0, 1, 5, 31, 32, 33, 100, 255} {
		got := make([]byte, n)
		fillByte(got, 'x')
		if !bytes.Equal(got, bytes.Repeat([]byte("x"), n)) {
			t.Fatalf("n=%d", n)
		}
	}
}

// TestDecodeIsBoundedByTheDeclaredLevel: a stream that claims level 1 may not
// make the decoder allocate more than a level-1 block, whatever follows.
func TestDecodeIsBoundedByTheDeclaredLevel(t *testing.T) {
	stream := compressed(t, bytes.Repeat([]byte("q"), 5000), 1)
	z := NewReader(bytes.NewReader(stream))
	if _, err := io.ReadAll(z); err != nil {
		t.Fatal(err)
	}
	if got, limit := len(z.tt), 100000; got != limit {
		t.Fatalf("block table is %d entries, want %d", got, limit)
	}
}

// seedFiles writes the fuzz corpus: UPDATE_SEEDS=1 go test -run TestWriteSeeds.
func TestWriteSeeds(t *testing.T) {
	if os.Getenv("UPDATE_SEEDS") == "" {
		t.Skip("set UPDATE_SEEDS=1 to rewrite testdata/fuzz")
	}
	dir := filepath.Join("testdata", "fuzz", "FuzzDecodeAgainstStdlib")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, s := range fuzzSeeds(t) {
		body := fmt.Sprintf("go test fuzz v1\n[]byte(%q)\n", s)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("seed%02d", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fuzzSeeds(t testing.TB) [][]byte {
	small := func(in []byte, level int) []byte {
		var buf bytes.Buffer
		z, _ := NewWriterLevel(&buf, level)
		_, _ = z.Write(in)
		_ = z.Close()
		return buf.Bytes()
	}
	return [][]byte{
		small(nil, 1),
		small([]byte("hello, hello, hello"), 1),
		small(bytes.Repeat([]byte("a"), 300), 1),
		small(allBytes(), 9),
		small(skewed()[:3000], 1),
		zeroCountStream(),
		append(small([]byte("one"), 1), small([]byte("two"), 2)...),
		[]byte("BZh9\x17rE8P\x90\x00\x00\x00\x00"),
	}
}

func FuzzDecodeAgainstStdlib(f *testing.F) {
	for _, s := range fuzzSeeds(f) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		agree(t, "fuzz", stream)
	})
}

// resumingSource ends with io.EOF after n bytes and then, wrongly, carries on.
type resumingSource struct {
	data []byte
	n    int
	cut  bool
}

func (s *resumingSource) Read(p []byte) (int, error) {
	if !s.cut {
		s.cut = true
		return copy(p, s.data[:s.n]), io.EOF
	}
	k := copy(p, s.data[s.n:])
	s.data = s.data[:s.n]
	if k == 0 {
		return 0, io.EOF
	}
	return k, nil
}

// TestASourceIsNotReadAfterItsError: once the source has said io.EOF the stream
// is over, whatever the source would return if asked again.
func TestASourceIsNotReadAfterItsError(t *testing.T) {
	stream := compressed(t, bytes.Repeat([]byte("resume "), 3000), 1)
	_, err := io.ReadAll(NewReader(&resumingSource{data: stream, n: len(stream) / 2}))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v, want an unexpected EOF", err)
	}
}
