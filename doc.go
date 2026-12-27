// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

// Package bzip2 implements the bzip2 compressed data format in pure Go, with no
// cgo.
//
// # The half that was missing
//
// Go's standard library has compress/bzip2, and it only DECOMPRESSES. So a
// program that can read a .tar.bz2 cannot write one, and the usual answer is to
// shell out to the bzip2 binary — which is a C program, an external dependency,
// and absent on most of the targets Go cross-compiles to.
//
// This package is the encoder, and a decoder that is faster than the standard
// library's (about 1.6 to 1.9 times, single core): a 10-bit lookup table in front
// of the Huffman tree, 64-bit refills, a slicing-by-8 CRC. It refuses what
// compress/bzip2 refuses, checks both checksums and reads concatenated streams,
// or exactly one stream with [WithSingleStream].
//
//	z := bzip2.NewWriter(f)
//	io.Copy(z, src)
//	z.Close()                 // the stream is complete only after this
//
//	r := bzip2.NewReader(f)
//	io.Copy(dst, r)
//
// # What bzip2 does
//
// Four transforms, in this order, and the interesting one is the second:
//
//   - a run-length pass, replacing runs of four or more identical bytes with four
//     of them and a count — which can GROW its input by a quarter, and is why the
//     block size bounds this pass's output rather than the caller's bytes;
//   - the Burrows-Wheeler transform, which sorts every cyclic rotation of the
//     block and keeps the last column. It compresses nothing by itself: it
//     rearranges the block so that bytes with similar contexts end up adjacent;
//   - move-to-front, which turns those adjacencies into small numbers and mostly
//     zeros, with the zero runs given their own two symbols;
//   - Huffman coding.
//
// # Levels
//
// A level is a block SIZE, from 100 KiB at 1 to 900 KiB at 9, not an effort
// setting. bzip2 does the same work either way; a larger block simply gives the
// transform more to find redundancy in. [DefaultLevel] is 9, which is what the
// reference implementation does when asked for nothing in particular.
//
// # How good is it
//
// Within about 1% of the reference on large inputs: a 17 MB Go binary is 0.02%
// larger than bzip2 -9 makes it, 33 MB of Go source in a tar 0.93% larger.
//
// Each block uses two to six Huffman tables, more for longer blocks. Groups of
// fifty symbols start spread over the tables in order, then four passes move each
// group to the table that codes it in the fewest bits and rebuild the tables.
//
// # Verification
//
// The encoder's round-trip corpus and an archive of several blocks are read back
// by two decoders written by other people: the standard library's
// compress/bzip2, and the reference bzip2 binary where one is installed (for the
// corpus, `bzip2 -t` too, which checks both checksums rather than merely
// parsing). Where it is installed, an empty stream is compared BYTE FOR BYTE with the
// reference's, at three levels, because an empty bzip2 file has no block in it
// and so nothing is left to choose.
package bzip2
