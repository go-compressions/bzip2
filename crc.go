// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import "encoding/binary"

// ⛔ This is CRC-32/BZIP2, which is NOT the CRC-32 everything else uses.
//
// The common one (hash/crc32.IEEE) is REFLECTED: it walks bits from the least
// significant end and uses the bit-reversed polynomial. bzip2's is
// unreflected -- the polynomial 0x04C11DB7 applied from the most significant
// end -- so the two give completely different values for the same bytes, and a
// decoder that checks the checksum rejects the archive with no hint that the
// only thing wrong was which CRC.
//
// The table and update below are the same shape the standard library's bzip2
// DECODER uses, which is the thing that will check them.
var crcTable [256]uint32

func init() {
	const poly = 0x04C11DB7
	for i := range crcTable {
		crc := uint32(i) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ poly
			} else {
				crc <<= 1
			}
		}
		crcTable[i] = crc
	}
}

// crcSlice[k][i] is the CRC register after byte i followed by k zero bytes,
// which lets crcUpdate fold eight bytes with eight independent loads.
var crcSlice [8][256]uint32

func init() {
	crcSlice[0] = crcTable
	for k := 1; k < 8; k++ {
		for i := range crcSlice[k] {
			p := crcSlice[k-1][i]
			crcSlice[k][i] = crcTable[byte(p>>24)] ^ p<<8
		}
	}
}

// crcUpdate is updateCRC, eight bytes at a time (slicing-by-8).
func crcUpdate(val uint32, b []byte) uint32 {
	crc := ^val
	for len(b) >= 8 {
		x := crc ^ binary.BigEndian.Uint32(b)
		crc = crcSlice[7][x>>24] ^ crcSlice[6][byte(x>>16)] ^
			crcSlice[5][byte(x>>8)] ^ crcSlice[4][byte(x)] ^
			crcSlice[3][b[4]] ^ crcSlice[2][b[5]] ^
			crcSlice[1][b[6]] ^ crcSlice[0][b[7]]
		b = b[8:]
	}
	for _, v := range b {
		crc = crcTable[byte(crc>>24)^v] ^ crc<<8
	}
	return ^crc
}

// combineCRC folds a block's CRC into the stream's.
//
// It is a rotate and an xor, not a sum: the stream CRC is defined as this exact
// fold, so it cannot be recomputed from the whole input afterwards.
func combineCRC(stream, block uint32) uint32 {
	return (stream<<1 | stream>>31) ^ block
}
