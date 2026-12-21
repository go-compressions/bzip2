// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

// blockSorter computes Burrows-Wheeler transforms and owns the working memory,
// so a Writer allocates it once and every block reuses it.
//
// # Why SA-IS, and why the least rotation
//
// bzip2 sorts the CYCLIC rotations of a block. A linear-time suffix sorter (SA-IS,
// sais.go) sorts SUFFIXES, and the two orders differ exactly where one suffix is
// a prefix of another: rotation order then depends on the wrapped-around bytes.
//
// The fix is a property of Lyndon words. Rotate the block to its LEAST rotation t
// (Booth's / the two-pointer minimal-rotation algorithm, O(n)). If t is a power
// of a Lyndon word -- which the least rotation always is -- then ordering the
// suffixes of t gives the order of the rotations of t: a suffix that is a proper
// prefix of another is also the smaller rotation. When t is a proper power u^k the
// rotations come in k identical copies, which the suffix order ties arbitrarily
// (the shorter suffix first), and equal rotations may be ordered either way: they
// have the same last byte, so the transformed column is identical.
//
// The rotations of t are the rotations of the block, so the column is the same;
// only the row of the unrotated block moves, to the row of rotation (n-r) mod n of
// t, where r is where the least rotation starts.
//
// Cost: one O(n) minimal-rotation scan, one O(n) copy, and SA-IS -- no doubled
// text, no sentinel, and a running time that does not depend on the data (all
// equal bytes, short periods and Fibonacci strings cost what random bytes cost,
// which a work-budgeted radix/quicksort cannot promise without its fallback).
type blockSorter struct {
	sa  []int32 // suffix array of the rotated block
	tmp []int32 // SA-IS bucket scratch: freq and bucket for 256 symbols
	rot []byte  // the block rotated to its least rotation
	out []byte  // the transformed column
}

// leastRotation returns the start of the lexicographically least rotation of s:
// the classic two-candidate scan, linear because each mismatch retires k+1
// candidates.
func leastRotation(s []byte) int {
	n := len(s)
	i, j, k := 0, 1, 0
	for i < n && j < n && k < n {
		a, b := s[i+k-wrap(i+k, n)], s[j+k-wrap(j+k, n)]
		switch {
		case a == b:
			k++
			continue
		case a > b:
			i += k + 1
		default:
			j += k + 1
		}
		if i == j {
			j++
		}
		k = 0
	}
	return min(i, j)
}

// wrap is n when idx has reached n, and zero otherwise: idx < 2n always holds in
// leastRotation, so one conditional subtraction replaces a modulo.
func wrap(idx, n int) int {
	if idx >= n {
		return n
	}
	return 0
}

// transform returns the Burrows-Wheeler transform of s and the row its unrotated
// form landed on. The returned column is owned by the sorter and valid until the
// next call.
func (b *blockSorter) transform(s []byte) (out []byte, origPtr int) {
	n := len(s)
	if cap(b.out) < n {
		b.out = make([]byte, n)
		b.rot = make([]byte, n)
		b.sa = make([]int32, n)
		b.tmp = make([]int32, 2*256)
	}
	out, rot, sa := b.out[:n], b.rot[:n], b.sa[:n]
	if n == 0 {
		return out, 0
	}

	r := leastRotation(s)
	copy(rot, s[r:])
	copy(rot[n-r:], s[:r])

	// Row of the unrotated block: it starts at index (n-r) mod n of rot.
	home := 0
	if r != 0 {
		home = n - r
	}
	if n == 1 {
		out[0] = rot[0]
		return out, 0
	}

	// The final induction scans leave the BWT byte in every slot of sa (see
	// sais_bwt.go), so there is no gather pass over rot.
	clear(sa)
	zeroRow, homeRow := saisBWT_8_32(rot, sa, b.tmp, home)
	for i, c := range sa {
		out[i] = byte(c)
	}
	out[zeroRow] = rot[n-1]
	return out, homeRow
}

// transform is the allocating form, for tests.
func transform(s []byte) (out []byte, origPtr int) {
	var b blockSorter
	return b.transform(s)
}
