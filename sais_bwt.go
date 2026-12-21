// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

// Direct BWT construction during the final induced scans.
//
// The idea is libsais's (Ilya Grebnov, Apache-2.0, https://github.com/IlyaGrebnov/libsais,
// src/libsais.c: libsais_final_bwt_scan_left_to_right_8u and
// libsais_final_bwt_scan_right_to_left_8u): the two last induction scans already
// load text[j-1] for every suffix j they consume, so they overwrite the consumed
// slot with that byte -- the BWT character -- instead of leaving the suffix index
// for a separate gather pass over a random-access text. This file adapts the idea
// to the Go SA-IS in sais.go, whose slot encoding differs from libsais's:
//
//   - a slot holding a positive index is a pending L-scan source;
//   - a slot holding a negative index is a pending S-scan source;
//   - a slot that no scan will read again holds its BWT byte (0..255, never read
//     as a source because both scans skip what they do not own).
//
// The suffix at index 0 has no predecessor: its slot stays 0 and the caller
// writes the last byte there. The row of one chosen suffix (the unrotated block)
// is recorded when that suffix is placed.
//
// Index arithmetic: every index is below len(text) <= maxBlock (900000) and is
// held in int32 (slots) or int (locals); the scans negate an index only after
// checking it is positive, so no value reaches MinInt32.

// saisBWT_8_32 runs SA-IS on text (the least rotation of a block) and leaves in
// sa, for every row, the BWT byte of the suffix order, except that row zeroRow
// (the row of suffix 0) holds 0 and must be set to text[len-1] by the caller.
// homeRow is the row of suffix `home`. len(text) must be >= 2; sa must be zeroed.
func saisBWT_8_32(text []byte, sa, tmp []int32, home int) (zeroRow, homeRow int) {
	const textMax = 256
	if len(sa) != len(text) || len(tmp) < textMax || len(text) < 2 {
		panic("bzip2: misuse of saisBWT_8_32")
	}
	var freq, bucket []int32
	if len(tmp) >= 2*textMax {
		freq, bucket = tmp[:textMax], tmp[textMax:2*textMax]
		freq[0] = -1
	} else {
		freq, bucket = nil, tmp[:textMax]
	}

	numLMS := placeLMS_8_32(text, sa, freq, bucket)
	if numLMS > 1 {
		induceSubL_8_32(text, sa, freq, bucket)
		induceSubS_8_32(text, sa, freq, bucket)
		length_8_32(text, sa, numLMS)
		maxID := assignID_8_32(text, sa, numLMS)
		if maxID < numLMS {
			map_32(sa, numLMS)
			recurse_32(sa, tmp, numLMS, maxID)
			unmap_8_32(text, sa, numLMS)
		} else {
			copy(sa, sa[len(sa)-numLMS:])
		}
		expand_8_32(text, freq, bucket, sa, numLMS)
	}
	zeroRow, homeRow = -1, -1
	induceLBWT_8_32(text, sa, freq, bucket, home, &zeroRow, &homeRow)
	induceSBWT_8_32(text, sa, freq, bucket, home, &zeroRow, &homeRow)
	tmp[0] = -1
	return zeroRow, homeRow
}

// induceLBWT_8_32 is induceL_8_32 with consumed slots rewritten to their BWT byte.
func induceLBWT_8_32(text []byte, sa, freq, bucket []int32, home int, zeroRow, homeRow *int) {
	bucketMin_8_32(text, freq, bucket)
	bucket = bucket[:256]

	// The implicit entry sa[-1] == len(text): place len(text)-1 first.
	k := len(text) - 1
	c0, c1 := text[k-1], text[k]
	k0 := k
	if c0 < c1 {
		k = -k
	}
	cB := c1
	b := bucket[cB]
	sa[b] = int32(k)
	if k0 == home {
		*homeRow = int(b)
	}
	b++

	for i := 0; i < len(sa); i++ {
		j := int(sa[i])
		if j <= 0 {
			continue
		}
		k := j - 1
		c1 := text[k]
		sa[i] = int32(c1) // consumed: the BWT byte of the suffix j
		k0 := k
		if k > 0 {
			if c0 := text[k-1]; c0 < c1 {
				k = -k
			}
		}
		if cB != c1 {
			bucket[cB] = b
			cB = c1
			b = bucket[cB]
		}
		sa[b] = int32(k)
		if k0 == home {
			*homeRow = int(b)
		}
		if k0 == 0 {
			*zeroRow = int(b)
		}
		b++
	}
}

// induceSBWT_8_32 is induceS_8_32 with every slot left holding its BWT byte.
func induceSBWT_8_32(text []byte, sa, freq, bucket []int32, home int, zeroRow, homeRow *int) {
	bucketMax_8_32(text, freq, bucket)
	bucket = bucket[:256]

	cB := byte(0)
	b := bucket[cB]

	for i := len(sa) - 1; i >= 0; i-- {
		j := int(sa[i])
		if j >= 0 {
			continue
		}
		j = -j
		k := j - 1
		c1 := text[k]
		sa[i] = int32(c1) // consumed: the BWT byte of the suffix j

		if cB != c1 {
			bucket[cB] = b
			cB = c1
			b = bucket[cB]
		}
		b--
		if k > 0 {
			if c0 := text[k-1]; c0 <= c1 {
				sa[b] = int32(-k) // still to be consumed by this scan
			} else {
				sa[b] = int32(c0) // k-1 is L-type: nothing left to induce
			}
		} else {
			sa[b] = 0
			*zeroRow = int(b)
		}
		if k == home {
			*homeRow = int(b)
		}
	}
}
