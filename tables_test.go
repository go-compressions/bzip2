// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	"io"
	"testing"
)

func TestTableCountSteps(t *testing.T) {
	for _, c := range []struct{ n, want int }{
		{1, 2}, {199, 2}, {200, 3}, {599, 3}, {600, 4}, {1199, 4},
		{1200, 5}, {2399, 5}, {2400, 6}, {900000, 6},
	} {
		if got := tableCount(c.n); got != c.want {
			t.Errorf("tableCount(%d) = %d, want %d", c.n, got, c.want)
		}
	}
}

// Selectors are move-to-front over the table numbers, each position in unary.
// The sequence 0 0 1 1 0 2 over three tables is 0, 0, 10, 0, 10, 110, which
// padded with zeros is 0x25 0x80.
func TestWriteSelectorsIsMoveToFrontInUnary(t *testing.T) {
	var buf bytes.Buffer
	z := &Writer{bw: newBitWriter(&buf)}
	z.writeSelectors([]uint8{0, 0, 1, 1, 0, 2}, 3)
	if err := z.bw.close(); err != nil {
		t.Fatal(err)
	}
	if want := []byte{0x25, 0x80}; !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("selectors = % x, want % x", buf.Bytes(), want)
	}
}

// groupCost is the number of bits sel and lengths code syms in.
func groupCost(syms []uint16, sel []uint8, lengths [][]uint8) int {
	n := 0
	for g, t := range sel {
		for _, s := range group(syms, g) {
			n += int(lengths[t][s])
		}
	}
	return n
}

// A block whose first half uses two symbols and second half two others is the
// case several tables exist for: each half gets its own table and the coded size
// is smaller than any single table can reach.
func TestChooseTablesSplitsRegimes(t *testing.T) {
	const alpha = 8
	var syms []uint16
	for i := range 1000 {
		syms = append(syms, uint16(i%2))
	}
	for i := range 1000 {
		syms = append(syms, uint16(5+i%2))
	}
	syms = append(syms, alpha-1) // end of block
	lengths, sel := chooseTables(syms, alpha, 2)
	if len(sel) != (len(syms)+groupSize-1)/groupSize {
		t.Fatalf("%d selectors for %d symbols", len(sel), len(syms))
	}
	if len(lengths) != 2 {
		t.Fatalf("%d tables, want 2", len(lengths))
	}
	for g, s := range sel {
		if int(s) >= len(lengths) {
			t.Fatalf("group %d selects table %d of %d", g, s, len(lengths))
		}
	}
	freq := make([]int32, alpha)
	for _, s := range syms {
		freq[s]++
	}
	one := codeLengths(freq, alpha)
	single := groupCost(syms, make([]uint8, len(sel)), [][]uint8{one})
	multi := groupCost(syms, sel, lengths)
	if multi >= single*3/4 {
		t.Errorf("two tables cost %d bits, one costs %d: regimes were not separated", multi, single)
	}
	if sel[0] == sel[len(sel)-2] {
		t.Errorf("first and last regime share table %d", sel[0])
	}
}

// The starting split is by position, so regimes that alternate group by group
// start on the wrong tables and only the passes can separate them.
func TestChooseTablesRefinementSeparatesInterleavedRegimes(t *testing.T) {
	const alpha = 8
	var syms []uint16
	for g := range 40 {
		for i := range groupSize {
			base := 0
			if g%2 == 1 {
				base = 5
			}
			syms = append(syms, uint16(base+i%2))
		}
	}
	syms = append(syms, alpha-1)
	lengths, sel := chooseTables(syms, alpha, 2)
	freq := make([]int32, alpha)
	for _, s := range syms {
		freq[s]++
	}
	single := groupCost(syms, make([]uint8, len(sel)), [][]uint8{codeLengths(freq, alpha)})
	multi := groupCost(syms, sel, lengths)
	if multi >= single*3/4 {
		t.Errorf("two tables cost %d bits, one costs %d: interleaved regimes were not separated", multi, single)
	}
	for g := 2; g < 40; g++ {
		if sel[g] != sel[g-2] {
			t.Fatalf("group %d chose table %d, group %d chose %d", g, sel[g], g-2, sel[g-2])
		}
	}
}

func TestChooseTablesTieTakesTheLowestTable(t *testing.T) {
	l := []uint8{3, 3}
	p := packLengths(nil, [][]uint8{l, l, l})
	if got := cheapestPacked([]uint16{0, 1}, p, 3); got != 0 {
		t.Errorf("tie chose table %d, want 0", got)
	}
	p = packLengths(nil, [][]uint8{{1, 5}, {5, 1}, {20, 20}})
	if got := cheapestPacked([]uint16{1}, p, 3); got != 1 {
		t.Errorf("chose table %d, want 1", got)
	}
	// The worst case the packing must hold: fifty symbols of twenty bits in
	// every one of six tables, 1000 each, still ten bits apiece.
	big := make([]uint16, groupSize)
	w := []uint8{20}
	p = packLengths(nil, [][]uint8{w, w, w, w, w, {19}})
	if got := cheapestPacked(big, p, 6); got != 5 {
		t.Errorf("full-width costs chose table %d, want 5", got)
	}
}

// Every table count is read back by the standard library, which checks both
// checksums.
func TestEveryTableCountRoundTrips(t *testing.T) {
	for _, n := range []int{50, 150, 400, 900, 1800, 4000, 30000, 200000} {
		in := make([]byte, 0, n)
		for len(in) < n {
			// Regimes of different statistics, so tables differ.
			in = append(in, pattern(700)...)
			in = append(in, bytes.Repeat([]byte("abcab"), 100)...)
			in = append(in, "the quick brown fox jumps over the lazy dog "...)
		}
		in = in[:n]
		got, err := io.ReadAll(stdbzip2.NewReader(bytes.NewReader(compressed(t, in, 9))))
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if !bytes.Equal(got, in) {
			t.Fatalf("n=%d: round trip differs", n)
		}
	}
}
