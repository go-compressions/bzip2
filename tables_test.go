// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	"fmt"
	"io"
	"os"
	"strings"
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

// TestTableThresholdsSizes is the measurement behind tableThresholds: the
// compressed size of every benchmark input, at level 9, with the thresholds at
// half, as they are, and at twice. It is a measurement, not an assertion, so it
// runs only with BZIP2_SIZES=1 (`offload test -run TestTableThresholdsSizes -v`
// with that set through --env).
func TestTableThresholdsSizes(t *testing.T) {
	if os.Getenv("BZIP2_SIZES") == "" {
		t.Skip("set BZIP2_SIZES=1 to measure")
	}
	saved := tableThresholds
	defer func() { tableThresholds = saved }()
	names, data := benchInputs(t)
	// A block has to be under 2400 symbols for the thresholds to matter, which is
	// an input of a few KiB: the whole inputs are one or many full blocks and do
	// not change at all. So the inputs are also cut into chunks of 256 B to 16 KiB,
	// 300 chunks each, each compressed as a stream of its own, and the sizes summed.
	type input struct {
		name string
		cuts [][]byte
	}
	scales := []float64{0.5, 1, 2, 4, 8} // scales[1] must be 1: the others are shown relative to it
	var inputs []input
	for _, name := range names {
		if strings.HasPrefix(name, "worst-") || name == "random" {
			continue
		}
		inputs = append(inputs, input{name + " whole", [][]byte{data[name]}})
		for _, size := range []int{256, 1024, 4096, 16384} {
			var cuts [][]byte
			for off := len(data[name]) / 3; len(cuts) < 300 && off+size <= len(data[name]); off += size {
				cuts = append(cuts, data[name][off:off+size])
			}
			inputs = append(inputs, input{fmt.Sprintf("%s %d B x%d", name, size, len(cuts)), cuts})
		}
	}
	for _, in := range inputs {
		var sizes []int
		for _, scale := range scales {
			for i, v := range saved {
				tableThresholds[i] = int(float64(v) * scale)
			}
			total := 0
			for _, c := range in.cuts {
				total += compressOurs(c)
			}
			sizes = append(sizes, total)
		}
		line := fmt.Sprintf("%-24s", in.name)
		for i, s := range sizes {
			line += fmt.Sprintf("  x%g: %9d (%.4f)", scales[i], s, float64(s)/float64(sizes[1]))
		}
		t.Log(line)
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
