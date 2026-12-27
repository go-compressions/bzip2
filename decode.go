// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"cmp"
	"encoding/binary"
	"io"
	"runtime"
	"slices"
)

// StructuralError is returned when the compressed data is syntactically
// invalid. Its text is the standard library's, so a program that matched on it
// keeps working; its type is not: it is this package's own, so a program that
// matches the standard library's bzip2.StructuralError with errors.As must be
// changed to match this one.
type StructuralError string

func (s StructuralError) Error() string { return "bzip2 data invalid: " + string(s) }

const (
	// lutBits is the width of the first-level Huffman lookup. Codes up to this
	// long are one table load; longer ones (rare: the frequent symbols get the
	// short codes) finish in a walk of a small binary tree.
	lutBits = 10

	inBufSize = 64 << 10
	groupSize = 50 // symbols coded with one table before the next selector
	maxTrees  = 6
	maxRepeat = 2 * 1024 * 1024 // the bound on a run-length count that keeps it from overflowing

	leafMark = 0x8000 // a tree child with this bit set is a symbol, not a node
)

// A huffTable decodes one of a block's Huffman codes.
//
// The code is built the way the standard library's decoder builds it, so that a
// stream means the same thing to both even when its lengths are not a complete
// prefix code: codes are assigned downwards from the longest, and a level of
// the trie where every code goes the same way costs no bit.
type huffTable struct {
	// lut is indexed by the next lutBits bits. An entry is symbol<<4 | length
	// for a code of length 1..lutBits, or node<<4 | 0 when the code is longer,
	// in which case the walk continues from nodes[node] after those bits.
	lut   [1 << lutBits]uint16
	nodes [258][2]uint16 // [bit]: a node index, or leafMark|symbol
	next  int
}

type codeSym struct {
	code uint32
	sym  uint16
}

// init builds the table from the code length of each symbol.
func (t *huffTable) init(lengths []uint8, cs *[258]codeSym) error {
	// Order the symbols by (length, symbol): a counting sort, since lengths are
	// 1..20.
	var start [maxCodeLen + 2]int
	for _, l := range lengths {
		start[l+1]++
	}
	for i := 1; i < len(start); i++ {
		start[i] += start[i-1]
	}
	var order [258]uint16
	for s, l := range lengths {
		order[start[l]] = uint16(s)
		start[l]++
	}

	// Assign codes from the longest, MSB-aligned in 32 bits. An oversubscribed
	// set of lengths wraps and collides, which is refused below.
	n := len(lengths)
	code := uint32(0)
	for i := n - 1; i >= 0; i-- {
		s := order[i]
		cs[n-1-i] = codeSym{code, s}
		code += 1 << (32 - lengths[s])
	}
	codes := cs[:n]
	slices.SortFunc(codes, func(a, b codeSym) int { return cmp.Compare(a.code, b.code) })
	for i := 1; i < n; i++ {
		if codes[i].code == codes[i-1].code {
			return StructuralError("equal symbols in Huffman tree")
		}
	}
	t.next = 0
	t.walk(codes, 0, 0, 0)
	return nil
}

// walk builds the subtree for cs, which share their top `level` bits and are
// distinct, so some bit at or below level separates them. depth is the number
// of bits the decoder has read to get here and prefix is those bits.
func (t *huffTable) walk(cs []codeSym, level, depth uint, prefix uint32) uint16 {
	if len(cs) == 1 {
		if depth <= lutBits {
			e := cs[0].sym<<4 | uint16(depth)
			lo := prefix << (lutBits - depth)
			for i := range uint32(1) << (lutBits - depth) {
				t.lut[lo+i] = e
			}
		}
		return leafMark | cs[0].sym
	}
	// cs is sorted, so the codes with this bit clear come first.
	k := len(cs)
	for i, c := range cs {
		if c.code>>(31-level)&1 != 0 {
			k = i
			break
		}
	}
	if k == 0 || k == len(cs) {
		// Every code goes the same way: a superfluous level, which the
		// decoder does not read a bit for.
		return t.walk(cs, level+1, depth, prefix)
	}
	var idx uint16
	if depth >= lutBits {
		idx = uint16(t.next)
		t.next++
	}
	if depth == lutBits {
		t.lut[prefix] = idx << 4
	}
	// The codes are assigned from the longest up, so they are the complement
	// of the usual canonical ones: a 1 in the stream is the side whose code
	// bit is clear.
	c0 := t.walk(cs[k:], level+1, depth+1, prefix<<1)
	c1 := t.walk(cs[:k], level+1, depth+1, prefix<<1|1)
	if depth >= lutBits {
		t.nodes[idx] = [2]uint16{c0, c1}
	}
	return idx
}

// A Reader decompresses bzip2 data. It decodes the same format as the standard
// library's compress/bzip2, including a stream that is several bzip2 streams
// concatenated, and gives the same verdict on the same input, with one known
// exception: a run-length count of zero ends the run here (as in the bzip2
// program), where the standard library lets the run continue, so such a stream
// decodes to different bytes.
//
// Like the standard library's decoder, and unlike the bzip2 program, a Reader
// reports bytes after the last stream as an error, and accepts a Huffman code
// that is incomplete. With WithSingleStream a second stream is such an error too.
//
// A Reader reads from its source in chunks, so it may consume more than the
// stream: the bytes after the last stream are not recoverable from the source.
//
// Memory is bounded by what the stream's header declares: one block-sized table
// (at most 900 KiB of 4-byte entries), the 64 KiB input buffer, the selectors
// (at most 32767 bytes) and about 20 KiB of decoding tables, whatever the
// input. The OUTPUT is not bounded by the input -- a run of equal bytes is a
// few bits -- but it is produced only as Read asks for it, never buffered.
//
// The zero value of a Reader is ready to use after Reset.
type Reader struct {
	src    io.Reader
	srcErr error // what src returned that has not been reported yet
	in     []byte
	pos    int // next unread byte of in
	end    int // end of valid bytes in in
	acc    uint64
	nacc   uint // valid bits at the top of acc; bits below them are zero or the next data
	err    error

	single    bool // WithSingleStream: nothing may follow the first stream
	started   bool // the first stream's "BZ" was read
	inBlock   bool
	blockSize int
	tt        []uint32

	// The current block's inverse-BWT walk and run-length state.
	nBlock  int
	tPos    uint32
	used    int
	prev    int // the last byte, or -1 after a run's count
	eq      int // how many times prev has repeated in a row
	runByte byte
	runLeft int
	wantCRC uint32
	crc     uint32
	fileCRC uint32
	cnt     [256]uint32
	sel     []uint8
	lengths [258]uint8
	scratch [258]codeSym
	tables  [maxTrees]huffTable

	// The parallel pipeline; see parallel_dec.go. workers is how many blocks are
	// decoded at once (0: GOMAXPROCS, 1: serial); par is non-nil only while the
	// pipeline is in use, and try asks the first Read to decide whether to start it.
	workers int
	try     bool
	par     *parState
	pipe    *pipeline
	cleanup runtime.Cleanup
}

// NewReader returns a Reader that decompresses r, using up to GOMAXPROCS cores
// on streams with several blocks. See NewReaderOptions and WithConcurrency.
func NewReader(r io.Reader) *Reader {
	z := &Reader{}
	z.Reset(r)
	return z
}

// Reset discards the state and starts decompressing r, keeping the buffers.
func (z *Reader) Reset(r io.Reader) {
	z.stopPipeline(true)
	z.try = z.workers != 1
	if z.in == nil {
		z.in = make([]byte, inBufSize)
	}
	z.src, z.srcErr, z.err = r, nil, nil
	z.pos, z.end, z.acc, z.nacc = 0, 0, 0, 0
	z.started, z.inBlock = false, false
}

func (z *Reader) fail(err error) {
	if z.err == nil {
		z.err = err
	}
}

// eofErr is what running out of input means: the source's own error if it had
// one, else a truncated stream.
func (z *Reader) eofErr() error {
	if z.srcErr != nil && z.srcErr != io.EOF {
		return z.srcErr
	}
	return io.ErrUnexpectedEOF
}

// more reads the next chunk of the source.
func (z *Reader) more() bool {
	if z.srcErr != nil {
		return false
	}
	for range 100 {
		n, err := z.src.Read(z.in)
		if err != nil {
			z.srcErr = err
		}
		if n > 0 {
			z.pos, z.end = 0, n
			return true
		}
		if err != nil {
			return false
		}
	}
	z.srcErr = io.ErrNoProgress
	return false
}

// fill tops the accumulator up to at least 56 bits, or as many as remain.
func (z *Reader) fill() {
	for z.nacc <= 56 {
		if z.pos == z.end && !z.more() {
			return
		}
		if z.end-z.pos >= 8 {
			z.acc |= binary.BigEndian.Uint64(z.in[z.pos:]) >> z.nacc
			adv := (63 - z.nacc) >> 3
			z.pos += int(adv)
			z.nacc += adv << 3
			return
		}
		z.acc |= uint64(z.in[z.pos]) << (56 - z.nacc)
		z.pos++
		z.nacc += 8
	}
}

// bits reads n (1..32) bits. Past an error, or the end of the input, it
// records the error and returns 0.
func (z *Reader) bits(n uint) uint32 {
	if z.nacc < n {
		z.fill()
		if z.nacc < n {
			z.fail(z.eofErr())
			return 0
		}
	}
	v := uint32(z.acc >> (64 - n))
	z.acc <<= n
	z.nacc -= n
	return v
}

// Read implements io.Reader.
func (z *Reader) Read(p []byte) (int, error) {
	if z.par != nil {
		return z.parRead(p)
	}
	if z.try {
		z.try = false
		if z.startParallel(); z.par != nil {
			return z.parRead(p)
		}
	}
	for {
		if z.err != nil {
			return 0, z.err
		}
		if z.inBlock {
			n := z.emit(p)
			if n > 0 {
				z.crc = crcUpdate(z.crc, p[:n])
				return n, nil
			}
			if len(p) == 0 {
				return 0, nil
			}
			if z.crc != z.wantCRC {
				z.err = StructuralError("block checksum mismatch")
				return 0, z.err
			}
			z.inBlock = false
		}
		z.step()
	}
}

// step reads whatever comes next: a stream header, a block, or the end of a
// stream. It leaves an error in z.err or a block ready to be emitted.
func (z *Reader) step() {
	if !z.started {
		if z.bits(16) != 'B'<<8|'Z' {
			z.fail(StructuralError("bad magic value"))
			return
		}
		z.setup()
		z.started = z.err == nil
		return
	}
	// At the end of the input the bits read as zeros and the error is already
	// recorded (fail keeps the first one), so zero falls into the default case.
	magic := uint64(z.bits(24))<<24 | uint64(z.bits(24))
	switch magic {
	case blockMagic:
		z.readBlock()
	case finalMagic:
		z.endStream()
	default:
		z.fail(StructuralError("bad magic value found"))
	}
}

// setup parses what follows the "BZ" of a stream header.
func (z *Reader) setup() {
	if z.bits(8) != 'h' {
		z.fail(StructuralError("non-Huffman entropy encoding"))
		return
	}
	level := z.bits(8)
	if level < '1' || level > '9' {
		z.fail(StructuralError("invalid compression level"))
		return
	}
	z.fileCRC = 0
	z.blockSize = 100 * 1000 * int(level-'0')
	if z.blockSize > len(z.tt) {
		z.tt = make([]uint32, z.blockSize)
	}
}

// endStream checks the stream CRC and looks for a concatenated stream.
func (z *Reader) endStream() {
	want := z.bits(32)
	if z.fileCRC != want {
		z.fail(StructuralError("file checksum mismatch"))
		return
	}
	// Streams start on a byte boundary.
	drop := z.nacc % 8
	z.acc <<= drop
	z.nacc -= drop
	z.fill()
	if z.nacc == 0 {
		if z.srcErr == io.EOF {
			z.fail(io.EOF)
		} else {
			z.fail(z.srcErr)
		}
		return
	}
	if z.single {
		z.fail(StructuralError("data after the end of the stream"))
		return
	}
	if z.bits(16) != 'B'<<8|'Z' {
		z.fail(StructuralError("bad magic value in continuation file"))
		return
	}
	z.setup()
}

// readBlock parses and entropy-decodes one block and sets up its inverse BWT.
func (z *Reader) readBlock() {
	z.wantCRC = z.bits(32)
	z.crc = 0
	z.fileCRC = combineCRC(z.fileCRC, z.wantCRC)
	if z.bits(1) != 0 {
		z.fail(StructuralError("deprecated randomized files"))
		return
	}
	origPtr := int(z.bits(24))

	// The symbols in use: a 16-bit map of which 16-symbol ranges, then a 16-bit
	// map for each range that is.
	var symbols [256]byte
	nSym := 0
	ranges := z.bits(16)
	for r := range uint32(16) {
		if ranges&(0x8000>>r) == 0 {
			continue
		}
		m := z.bits(16)
		for s := range uint32(16) {
			if m&(0x8000>>s) != 0 {
				symbols[nSym&255] = byte(16*r + s)
				nSym++
			}
		}
	}
	if nSym == 0 {
		z.fail(StructuralError("no symbols in input"))
		return
	}

	numTrees := int(z.bits(3))
	if numTrees < 2 || numTrees > maxTrees {
		z.fail(StructuralError("invalid number of Huffman trees"))
		return
	}
	numSel := int(z.bits(15))

	// The table used for each group of 50 symbols, move-to-front coded, each
	// index in unary.
	z.sel = slices.Grow(z.sel[:0], numSel)
	order := [maxTrees]uint8{0, 1, 2, 3, 4, 5}
	for range numSel {
		c := 0
		for z.bits(1) == 1 {
			c++
			// Refuse as soon as the index is out of range: the run of one bits
			// is as long as the input makes it, and neither the count nor the
			// time spent on it may depend on that length.
			if c >= numTrees {
				z.fail(StructuralError("tree index too large"))
				return
			}
		}
		v := order[c]
		copy(order[1:c+1], order[:c])
		order[0] = v
		z.sel = append(z.sel, v)
	}

	// The code lengths, delta coded from a 5-bit start, one set per table.
	alphaSize := nSym + 2
	lengths := z.lengths[:alphaSize]
	for t := range numTrees {
		length := int(z.bits(5))
		for j := range lengths {
			for {
				if length < 1 || length > maxCodeLen {
					z.fail(StructuralError("Huffman length out of range"))
					return
				}
				if z.bits(1) == 0 {
					break
				}
				if z.bits(1) == 0 {
					length++
				} else {
					length--
				}
			}
			lengths[j] = uint8(length)
		}
		if err := z.tables[t].init(lengths, &z.scratch); err != nil {
			z.fail(err)
			return
		}
	}
	if numSel == 0 {
		z.fail(StructuralError("no tree selectors given"))
		return
	}

	// No check of z.err here: a failed read leaves n within the block and the
	// first error is the one kept, so going on only wastes work on a block that
	// the caller will never see (the same holds for the reads above).
	n := z.decodeSymbols(&symbols, alphaSize)
	if origPtr >= n {
		z.fail(StructuralError("origPtr out of bounds"))
		return
	}

	// The inverse BWT, "single array" form: the low 8 bits of tt[i] are the
	// byte, and the upper 24 become the index of the byte that follows it.
	tt := z.tt[:n]
	sum := uint32(0)
	for i, c := range z.cnt {
		z.cnt[i] = sum
		sum += c
	}
	for i := range tt {
		b := tt[i] & 0xff
		tt[z.cnt[b]] |= uint32(i) << 8
		z.cnt[b]++
	}
	z.tPos = tt[origPtr] >> 8
	z.nBlock, z.used = n, 0
	z.prev, z.eq, z.runLeft = -1, 0, 0
	z.inBlock = true
}

// decodeSymbols is the entropy decoder: Huffman, run-length of zeros (RUNA and
// RUNB) and move-to-front, merged. It stores the block's bytes in z.tt, counts
// them in z.cnt, and returns how many there are.
func (z *Reader) decodeSymbols(symbols *[256]byte, alphaSize int) int {
	mtf := *symbols
	z.cnt = [256]uint32{}
	cnt := &z.cnt
	tt := z.tt[:z.blockSize]
	eob := uint16(alphaSize - 1)
	n := 0
	repeat, power := 0, 0

	acc, nacc, pos, end, in := z.acc, z.nacc, z.pos, z.end, z.in
	var bad error
	si := 0
outer:
	for {
		if si >= len(z.sel) {
			bad = StructuralError("insufficient selector indices for number of symbols")
			break
		}
		tab := &z.tables[z.sel[si]]
		si++
		for range groupSize {
			if nacc < 32 {
				if end-pos >= 8 {
					acc |= binary.BigEndian.Uint64(in[pos:]) >> nacc
					adv := (63 - nacc) >> 3
					pos += int(adv)
					nacc += adv << 3
				} else {
					z.acc, z.nacc, z.pos = acc, nacc, pos
					z.fill()
					acc, nacc, pos, end, in = z.acc, z.nacc, z.pos, z.end, z.in
				}
			}
			e := tab.lut[acc>>(64-lutBits)]
			l := uint(e & 15)
			var sym uint16
			if l != 0 {
				if l > nacc {
					bad = z.eofErr()
					break outer
				}
				acc <<= l
				nacc -= l
				sym = e >> 4
			} else {
				if nacc < lutBits {
					bad = z.eofErr()
					break outer
				}
				acc <<= lutBits
				nacc -= lutBits
				node := e >> 4
				for {
					if nacc == 0 {
						bad = z.eofErr()
						break outer
					}
					c := tab.nodes[node][acc>>63]
					acc <<= 1
					nacc--
					if c&leafMark != 0 {
						sym = c &^ leafMark
						break
					}
					node = c
				}
			}

			if sym < 2 {
				// RUNA / RUNB: digits of a bijective base-2 run length of the
				// byte at the front of the move-to-front list.
				if repeat == 0 {
					power = 1
				}
				repeat += power << sym
				power <<= 1
				if repeat > maxRepeat {
					bad = StructuralError("repeat count too large")
					break outer
				}
				continue
			}
			if repeat > 0 {
				if repeat > len(tt)-n {
					bad = StructuralError("repeats past end of block")
					break outer
				}
				b := mtf[0]
				fillWord(tt[n:n+repeat], uint32(b))
				cnt[b] += uint32(repeat)
				n += repeat
				repeat = 0
			}
			if sym == eob {
				break outer
			}
			if n >= len(tt) {
				bad = StructuralError("data exceeds block size")
				break outer
			}
			// Symbol v>=2 is move-to-front position v-1: position 0 is only
			// ever coded as a run.
			idx := int(sym) - 1
			b := mtf[uint8(idx)]
			if idx < 16 {
				for j := idx; j > 0; j-- {
					mtf[uint8(j)] = mtf[uint8(j-1)]
				}
			} else {
				copy(mtf[1:idx+1], mtf[:idx])
			}
			mtf[0] = b
			tt[n] = uint32(b)
			cnt[b]++
			n++
		}
	}
	z.acc, z.nacc, z.pos = acc, nacc, pos
	if bad != nil {
		z.fail(bad)
	}
	return n
}

func fillWord(dst []uint32, v uint32) {
	for i := range dst {
		dst[i] = v
	}
}

func fillByte(dst []byte, b byte) {
	if len(dst) < 32 {
		for i := range dst {
			dst[i] = b
		}
		return
	}
	dst[0] = b
	for k := 1; k < len(dst); k *= 2 {
		copy(dst[k:], dst[:k])
	}
}

// emit undoes the run-length coding that was applied to the input before the
// BWT -- four equal bytes are followed by a count of further copies -- while
// walking the inverse BWT, and writes up to len(dst) bytes.
func (z *Reader) emit(dst []byte) int {
	n := 0
	tt := z.tt[:z.nBlock]
	tPos, used := z.tPos, z.used
	prev, eq := z.prev, z.eq
	runByte, runLeft := z.runByte, z.runLeft
	for n < len(dst) {
		if runLeft > 0 {
			m := min(runLeft, len(dst)-n)
			fillByte(dst[n:n+m], runByte)
			n += m
			runLeft -= m
			continue
		}
		if used >= len(tt) {
			break
		}
		tPos = tt[tPos]
		b := byte(tPos)
		tPos >>= 8
		used++
		if eq == 4 {
			// b is the count of copies beyond the four. The run is over:
			// whatever follows starts afresh even if it is the same byte.
			runByte, runLeft = byte(prev), int(b)
			prev, eq = -1, 0
			continue
		}
		if int(b) == prev {
			eq++
		} else {
			prev, eq = int(b), 1
		}
		dst[n] = b
		n++
	}
	z.tPos, z.used = tPos, used
	z.prev, z.eq = prev, eq
	z.runByte, z.runLeft = runByte, runLeft
	return n
}
