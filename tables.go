// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

// groupSize is how many symbols share one selector. It is fixed by the format.
const groupSize = 50

// refinePasses is how many times the table assignment is redone. Each pass
// assigns every group to the table that codes it in the fewest bits, then
// rebuilds every table from the groups it was given; the total never grows, and
// it flattens out after a handful of passes.
const refinePasses = 4

// tableCount picks how many tables to use for a block of n symbols.
//
// A table costs its code lengths -- tens of bytes -- and a selector costs a few
// bits per group, so a table only pays for itself when there are enough groups
// for it to specialise. The thresholds are where, on the corpora in the README,
// one more table stopped shrinking the output.
func tableCount(n int) int {
	switch {
	case n < 200:
		return 2
	case n < 600:
		return 3
	case n < 1200:
		return 4
	case n < 2400:
		return 5
	}
	return 6
}

// chooseTables builds nTables code-length tables for syms and says which table
// codes each group of groupSize symbols. alphaSize bounds every symbol.
//
// The start is a split of the block, in order, into nTables stretches of about
// equal symbol count, each giving one table its first statistics: neighbouring
// groups resemble each other, so this begins near a good answer. The passes
// then move groups between tables wherever that saves bits.
func chooseTables(syms []uint16, alphaSize, nTables int) (lengths [][]uint8, sel []uint8) {
	numGroups := (len(syms) + groupSize - 1) / groupSize
	sel = make([]uint8, numGroups)
	for g := range sel {
		sel[g] = uint8(g * nTables / numGroups)
	}
	freq := make([][]int32, nTables)
	for t := range freq {
		freq[t] = make([]int32, alphaSize)
	}
	lengths = make([][]uint8, nTables)
	var packed []uint64
	for pass := range refinePasses + 1 {
		for t := range freq {
			clear(freq[t])
		}
		for g, t := range sel {
			f := freq[t]
			for _, s := range group(syms, g) {
				f[s]++
			}
		}
		for t := range lengths {
			lengths[t] = codeLengths(freq[t], alphaSize)
		}
		// The last round only builds the tables for the assignment the one
		// before it made, so the tables and the selectors always agree.
		if pass < refinePasses {
			packed = packLengths(packed, lengths)
			for g := range sel {
				sel[g] = cheapestPacked(group(syms, g), packed, nTables)
			}
		}
	}
	return lengths, sel
}

// costBits is the width of one table's running cost inside a packed word. A group
// holds fifty symbols of at most maxCodeLen (20) bits, so 1000 at most, which
// fits in ten bits; six tables fit in a 64-bit word.
const costBits = 10

// packLengths puts every table's length for a symbol in one word, table t in
// bits costBits*t. Adding the words of a group's symbols then totals all the
// tables' costs at once, one lookup and one add per symbol instead of one per
// table.
func packLengths(dst []uint64, lengths [][]uint8) []uint64 {
	dst = dst[:0]
	for s := range lengths[0] {
		var w uint64
		for t, l := range lengths {
			w |= uint64(l[s]) << (costBits * uint(t))
		}
		dst = append(dst, w)
	}
	return dst
}

// cheapestPacked returns the table that codes grp in the fewest bits, the lowest
// index winning a tie, from the words packLengths made.
func cheapestPacked(grp []uint16, packed []uint64, nTables int) uint8 {
	var sum uint64
	for _, s := range grp {
		sum += packed[s]
	}
	best, bestCost := 0, uint64(1<<costBits)
	for t := range nTables {
		if c := sum >> (costBits * uint(t)) & (1<<costBits - 1); c < bestCost {
			best, bestCost = t, c
		}
	}
	return uint8(best)
}

// group returns the g-th group of syms.
func group(syms []uint16, g int) []uint16 {
	return syms[g*groupSize : min((g+1)*groupSize, len(syms))]
}

// writeSelectors emits the table chosen for each group: move-to-front over the
// table numbers, each position then in unary, that many set bits and a clear one.
//
// Neighbouring groups tend to take the same table, so most positions are 0 and
// cost one bit.
func (z *Writer) writeSelectors(sel []uint8, nTables int) {
	var order [maxTables]uint8
	for t := range nTables {
		order[t] = uint8(t)
	}
	for _, t := range sel {
		j := 0
		for order[j] != t {
			j++
		}
		copy(order[1:j+1], order[:j])
		order[0] = t
		z.bw.writeBits(uint(j+1), uint64(1)<<uint(j+1)-2) // j ones, then a zero
	}
}

// writeGroups writes every symbol with the table its group selected.
func (z *Writer) writeGroups(syms []uint16, sel []uint8, lengths [][]uint8, codes [][]uint32) {
	for g, t := range sel {
		z.bw.writeSymbols(group(syms, g), lengths[t], codes[t])
	}
}

// maxTables is the most tables the format allows in a block.
const maxTables = 6
