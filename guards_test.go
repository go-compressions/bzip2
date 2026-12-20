// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestWrapIsOneConditionalSubtraction(t *testing.T) {
	for _, c := range []struct{ idx, n, want int }{
		{0, 5, 0}, {4, 5, 0}, {5, 5, 5}, {6, 5, 5}, {9, 5, 5}, {1, 1, 1}, {0, 1, 0},
	} {
		if got := wrap(c.idx, c.n); got != c.want {
			t.Errorf("wrap(%d, %d) = %d, want %d", c.idx, c.n, got, c.want)
		}
	}
}

func TestTransformOfNothing(t *testing.T) {
	var b blockSorter
	out, p := b.transform(nil)
	if len(out) != 0 || p != 0 {
		t.Fatalf("transform(nil) = %v, %d", out, p)
	}
	// A sorter that has held a block must still answer an empty one with an
	// empty column, not with the previous block's.
	b.transform([]byte("banana"))
	out, p = b.transform([]byte{})
	if len(out) != 0 || p != 0 {
		t.Fatalf("transform of empty after a block = %v, %d", out, p)
	}
}

// within fails the test instead of hanging it: a mutant that removes a base case
// loops, and a hang tells nothing.
func within(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// A spinning goroutine can keep a test binary from ending; a panic
		// ends it with a verdict.
		panic("did not return within 5 s")
	}
}

func TestSaisBaseCases(t *testing.T) {
	tmp := make([]int32, 512)
	within(t, func() {
		sais_8_32(nil, 256, nil, tmp)
		sa := []int32{7}
		sais_8_32([]byte{'x'}, 256, sa, tmp)
		if sa[0] != 0 {
			t.Errorf("one byte: sa = %v", sa)
		}
		sais_32(nil, 256, nil, tmp)
		sa = []int32{7}
		sais_32([]int32{3}, 256, sa, tmp)
		if sa[0] != 0 {
			t.Errorf("one int32: sa = %v", sa)
		}
	})
	// The base cases touch nothing: not tmp, and nothing is allocated.
	for i := range tmp {
		tmp[i] = 9
	}
	sa := []int32{7}
	text, text32 := []byte{'x'}, []int32{3}
	allocs := testing.AllocsPerRun(20, func() {
		sais_8_32(text, 256, sa, tmp)
		sais_8_32(nil, 256, nil, tmp)
		sais_32(text32, 256, sa, tmp)
		sais_32(nil, 256, nil, tmp)
	})
	if allocs != 0 {
		t.Errorf("base cases allocate %v times", allocs)
	}
	if !slices.Equal(tmp, slices.Repeat([]int32{9}, 512)) {
		t.Error("a base case wrote to tmp")
	}
}

func TestFreqIsComputedOnlyWhenMissing(t *testing.T) {
	text := []byte{1, 1, 2}
	text32 := []int32{1, 1, 2}
	for name, run := range map[string]func(freq, bucket []int32) []int32{
		"8":  func(f, b []int32) []int32 { return freq_8_32(text, f, b) },
		"32": func(f, b []int32) []int32 { return freq_32(text32, f, b) },
	} {
		// Already computed (freq[0] >= 0): returned as is, bucket untouched.
		fill := func(v ...int32) []int32 {
			s := slices.Repeat([]int32{4}, 256)
			copy(s, v)
			return s
		}
		counted := fill(0, 2, 1)
		clear(counted[3:])
		freq := fill(5, 6, 7, 8)
		keep := slices.Clone(freq)
		bucket := fill(1, 1, 1, 1)
		keepB := slices.Clone(bucket)
		got := run(freq, bucket)
		if &got[0] != &freq[0] || !slices.Equal(freq, keep) || !slices.Equal(bucket, keepB) {
			t.Errorf("%s: a computed freq was recomputed", name)
		}
		// Marked stale (freq[0] < 0): recomputed in place.
		freq = fill(-1, 6, 7, 8)
		got = run(freq, bucket)
		if &got[0] != &freq[0] || !slices.Equal(freq, counted) {
			t.Errorf("%s: a stale freq was not recomputed: %v", name, freq[:4])
		}
		// No freq at all: counted into bucket.
		bucket = fill(9, 9, 9, 9)
		got = run(nil, bucket)
		if &got[0] != &bucket[0] || !slices.Equal(bucket, counted) {
			t.Errorf("%s: nil freq did not use bucket: %v", name, bucket[:4])
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestWriteSymbolsAfterAnErrorWritesNothing(t *testing.T) {
	b := newBitWriter(failWriter{})
	b.err = errors.New("earlier")
	b.writeSymbols([]uint16{0, 1, 0}, []uint8{3, 3}, []uint32{5, 2})
	if len(b.buf) != 0 || b.n != 0 || b.acc != 0 {
		t.Fatalf("a failed writer accumulated bits: buf %v n %d acc %d", b.buf, b.n, b.acc)
	}
}

func TestWriteSymbolsMatchesWriteBits(t *testing.T) {
	lengths := []uint8{1, 3, 7, 13, 17, 20}
	codes := []uint32{1, 5, 99, 4000, 100000, 1<<20 - 3}
	var syms []uint16
	for i := range 5000 {
		syms = append(syms, uint16((i*7+i/3)%len(lengths)))
	}
	var a, c countingBuf
	x, y := newBitWriter(&a), newBitWriter(&c)
	x.writeBits(3, 5)
	y.writeBits(3, 5)
	x.writeSymbols(syms, lengths, codes)
	for _, s := range syms {
		y.writeBits(uint(lengths[s]), uint64(codes[s]))
	}
	x.writeBits(5, 9)
	y.writeBits(5, 9)
	x.close()
	y.close()
	if !slices.Equal(a, c) {
		t.Fatalf("writeSymbols differs from writeBits (%d and %d bytes)", len(a), len(c))
	}
}

type countingBuf []byte

func (c *countingBuf) Write(p []byte) (int, error) { *c = append(*c, p...); return len(p), nil }
