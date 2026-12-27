// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"sync"
)

// The parallel decoder.
//
// A bzip2 block starts with a 48-bit magic number and, unlike a gzip member, is
// not byte-aligned: blocks are found by scanning the compressed stream for the
// magic at EVERY bit offset. That is the one serial step, and it is cheap (a
// byte-table filter rejects 97% of the positions). The scan is a hint, never a
// fact: the magic can occur by chance inside a block's data, and a hostile file
// can put it there on purpose.
//
// So nothing found by the scan is trusted until it has been CHAINED to the
// stream header: the consumer keeps the bit position `pos` where the next block
// must start, begins at 32 (after "BZh9"), and accepts a decoded block only if it
// started at `pos`; the block's decoded END is the next `pos`. A block decoded at
// `pos` is, bit for bit, what the serial decoder decodes there. Anything else (a
// false magic, a corrupt block, a block that does not end where the next magic
// is, a short trailer, trailing bytes) makes the Reader hand the bytes from `pos`
// on to the ordinary serial decoder, which then produces the exact output and the
// exact error it always would. Parallelism changes the speed, never the answer.
//
// Pipeline: one splitter goroutine cuts the stream into segments at the magics,
// `workers` goroutines decode the block segments, and Read (the consumer)
// takes the segments in order.
var (
	// parProbe is how much input is read before deciding to go parallel: a
	// stream that ends sooner is decoded serially, without a goroutine.
	parProbe = 256 << 10
	// parMaxSegment bounds the bytes between two magics. A real block never
	// exceeds about 3 MB compressed; a stream without magics is cut here.
	parMaxSegment = 4 << 20
)

const (
	// After parTinyAfter segments whose mean length is below parTinyBytes, the
	// Reader decodes serially: a real block is tens of KiB at least.
	parTinyAfter = 64
	parTinyBytes = 8 << 10

	splitChunk = 64 << 10
	maxBlock   = 900000
	parOutCap  = 2 << 20 // decoded bytes a worker produces ahead of the consumer
)

// ErrReaderClosed is returned by a Reader that has been closed.
var ErrReaderClosed = errors.New("bzip2: reader is closed")

type segKind uint8

const (
	segPre   segKind = iota // the bytes before the first magic: the stream header
	segBlock                // starts with a block magic
	segFinal                // starts with an end-of-stream magic
	segCont                 // a stretch with no magic in it (longer than parMaxSegment)
)

// A seg is the bytes from one magic to the next.
type seg struct {
	kind  segKind
	start int64  // absolute byte offset of buf[0]
	off   uint   // bit of buf[0] where the magic starts
	buf   []byte // buf[:n] is the segment's own; buf[n:] (<= 1 byte) is the next one's first
	n     int
	last  bool  // the source ended after this segment
	err   error // with last: why (io.EOF at a clean end)

	// block segments only
	done chan struct{} // closed when a worker has finished
	ok   bool
	ctx  *pctx
	end  uint64 // bit just past the block, relative to buf[0]
}

// A pctx is one worker's decoder state, reused from block to block.
type pctx struct {
	r   Reader
	out []byte // the first decoded bytes of the block
	n   int
}

func (c *pctx) decode(s *seg) bool {
	r := &c.r
	if r.tt == nil {
		r.tt = make([]uint32, maxBlock)
		c.out = make([]byte, parOutCap)
	}
	r.in, r.pos, r.end = s.buf, 0, len(s.buf)
	r.acc, r.nacc, r.err, r.srcErr = 0, 0, nil, io.EOF
	r.blockSize = maxBlock
	if s.off > 0 {
		r.bits(s.off)
	}
	r.bits(24)
	r.bits(24) // the magic, already matched by the splitter
	r.readBlock()
	if r.err != nil {
		return false
	}
	c.n = r.emit(c.out)
	r.crc = crcUpdate(r.crc, c.out[:c.n])
	s.end = uint64(8*r.pos) - uint64(r.nacc)
	return true
}

type pipeline struct {
	out   chan *seg  // every segment, in stream order
	jobs  chan *seg  // the block segments, in stream order
	free  chan *pctx // decoder contexts; nil means "not allocated yet"
	stop  chan struct{}
	skipc chan struct{} // closed when the consumer has given up on the workers
	// splitDone is closed when the splitter has returned: it reads no more.
	splitDone chan struct{}
	once      sync.Once
	skip      sync.Once
	// maxSeg is parMaxSegment when the pipeline was built: the splitter outlives
	// the call that made it, so it must not read the package variable.
	maxSeg int
}

func (pl *pipeline) shutdown() { pl.once.Do(func() { close(pl.stop) }) }
func (pl *pipeline) giveUp()   { pl.skip.Do(func() { close(pl.skipc) }) }

func newPipeline(src io.Reader, head []byte, workers int) *pipeline {
	pl := &pipeline{
		out:   make(chan *seg, 2*workers+2),
		jobs:  make(chan *seg, workers),
		free:  make(chan *pctx, workers+2),
		stop:  make(chan struct{}),
		skipc: make(chan struct{}),

		splitDone: make(chan struct{}),

		maxSeg: parMaxSegment,
	}
	for range cap(pl.free) {
		pl.free <- nil
	}
	for range workers {
		go pl.worker()
	}
	go pl.split(src, head)
	return pl
}

// worker takes a context BEFORE a job. Jobs are taken in stream order, so the
// job the consumer is waiting for always already owns its context: contexts
// held by finished later blocks cannot starve it.
func (pl *pipeline) worker() {
	for {
		var c *pctx
		select {
		case c = <-pl.free:
		case <-pl.skipc:
		case <-pl.stop:
			return
		}
		var s *seg
		select {
		case j, ok := <-pl.jobs:
			if !ok {
				return
			}
			s = j
		case <-pl.stop:
			return
		}
		select {
		case <-pl.skipc:
		default:
			if c == nil {
				c = new(pctx)
			}
			s.ok = c.decode(s)
			s.ctx = c
		}
		close(s.done)
	}
}

// candTab marks the byte values that can be the second byte of a magic found at
// any bit offset: with the magic starting at bit o of byte j, byte j+1 holds
// magic bits 8-o .. 15-o.
var candTab = func() (t [256]bool) {
	for o := range uint(8) {
		t[byte(uint64(blockMagic)>>(32+o))] = true
		t[byte(uint64(finalMagic)>>(32+o))] = true
	}
	return
}()

func (pl *pipeline) send(s *seg) bool {
	if s.kind == segBlock {
		s.done = make(chan struct{})
		select {
		case pl.jobs <- s:
		case <-pl.stop:
			return false
		}
	}
	select {
	case pl.out <- s:
		return true
	case <-pl.stop:
		return false
	}
}

// split reads the source, finds the magics and sends the segments.
func (pl *pipeline) split(src io.Reader, buf []byte) {
	defer close(pl.splitDone)
	defer close(pl.out)
	defer close(pl.jobs)
	var (
		start int64
		kind  = segPre
		off   uint
		scan  = 1
		chunk = make([]byte, splitChunk)
		zero  int
		err   error
	)
	for {
		select {
		case <-pl.skipc:
			// The consumer has gone serial: nobody wants magics any more.
			pl.passthrough(src, buf, start, err)
			return
		default:
		}
		i := scan
		for ; i+5 < len(buf); i++ {
			if !candTab[buf[i]] {
				continue
			}
			j := i - 1
			v := uint64(buf[j])<<48 | uint64(buf[j+1])<<40 | uint64(buf[j+2])<<32 |
				uint64(buf[j+3])<<24 | uint64(buf[j+4])<<16 | uint64(buf[j+5])<<8 | uint64(buf[j+6])
			hit, ho := segPre, uint(0)
			for o := range uint(8) {
				m := v >> (8 - o) & (1<<48 - 1)
				if m == blockMagic {
					hit, ho = segBlock, o
				} else if m == finalMagic {
					hit, ho = segFinal, o
				}
			}
			if hit == segPre {
				continue
			}
			if !pl.send(&seg{kind: kind, start: start, off: off, buf: buf[: j+1 : j+1], n: j}) {
				return
			}
			// The sent segment is a read-only view of buf[:j+1] (capacity capped);
			// the splitter goes on in the same array, from j. Appends write past
			// len(buf), never inside a sent view: no copy, no allocation per magic.
			buf = buf[j:]
			start += int64(j)
			kind, off = hit, ho
			i = 6 // the loop's i++ makes it 7: past the magic just found
		}
		scan = i
		if err != nil {
			pl.send(&seg{kind: kind, start: start, off: off, buf: buf, n: len(buf), last: true, err: err})
			return
		}
		if len(buf) > pl.maxSeg {
			if !pl.send(&seg{kind: kind, start: start, off: off, buf: buf, n: len(buf)}) {
				return
			}
			start += int64(len(buf))
			kind, off, scan = segCont, 0, 1
			buf = make([]byte, 0, splitChunk)
		}
		var n int
		n, err = src.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if n == 0 && err == nil {
			if zero++; zero >= 100 {
				err = io.ErrNoProgress
			}
		} else {
			zero = 0
		}
	}
}

// passthrough forwards the rest of the source as plain segments, without looking
// for magics: it is what the splitter does once the consumer has fallen back.
func (pl *pipeline) passthrough(src io.Reader, buf []byte, start int64, err error) {
	zero := 0
	// Reads land in the unused tail of one array and each segment is a capped
	// view of what a read filled: a short read (a one-byte reader) costs no
	// allocation; a new array is made only when this one is full.
	arr := make([]byte, splitChunk)
	used := 0
	for {
		if len(buf) > 0 || err != nil {
			if !pl.send(&seg{kind: segCont, start: start, buf: buf, n: len(buf), last: err != nil, err: err}) {
				return
			}
			start += int64(len(buf))
		}
		if err != nil {
			return
		}
		if used == len(arr) {
			arr, used = make([]byte, splitChunk), 0
		}
		var n int
		n, err = src.Read(arr[used:])
		buf = arr[used : used+n : used+n]
		used += n
		if n == 0 && err == nil {
			if zero++; zero >= 100 {
				err = io.ErrNoProgress
			}
		} else {
			zero = 0
		}
	}
}

// parState is the consumer's side.
type parState struct {
	pl        *pipeline
	stage     int    // 0: waiting for the stream header; 1: chaining blocks
	pos       uint64 // absolute bit where the next block or end-of-stream magic must start
	blockSize int
	prev, it  *seg  // the last segment fully used, and the one being examined
	cur       *seg  // the block being delivered
	off       int   // bytes of cur.ctx.out already delivered
	nseg      int   // segments taken so far, and their bytes: the mean size decides
	nbytes    int64 // whether the pipeline is worth its hand-offs
}

// startParallel decides, on the first Read, between the serial decoder and the
// pipeline, and starts the pipeline.
func (z *Reader) startParallel() {
	w := z.workers
	if w < 1 {
		w = runtime.GOMAXPROCS(0)
	}
	w = min(w, MaxConcurrency)
	if w < 2 {
		return
	}
	head := make([]byte, parProbe)
	n, err := readFull(z.src, head)
	head = head[:n]
	if err != nil {
		// A short stream: not worth a goroutine. Hand what was read back.
		z.src = io.MultiReader(bytes.NewReader(head), errReader{err})
		return
	}
	pl := newPipeline(z.src, head, w)
	z.par = &parState{pl: pl}
	z.pipe = pl
	z.cleanup = runtime.AddCleanup(z, (*pipeline).shutdown, pl)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// readFull is io.ReadFull with the serial decoder's limit on empty reads.
func readFull(src io.Reader, buf []byte) (n int, err error) {
	for zero := 0; n < len(buf); {
		m, e := src.Read(buf[n:])
		n += m
		if e != nil {
			return n, e
		}
		if m > 0 {
			zero = 0
		} else if zero++; zero >= 100 {
			return n, io.ErrNoProgress
		}
	}
	return n, nil
}

// stopPipeline releases the goroutines of a pipeline, if there is one. With join
// it also waits for the splitter to be done with the source, so that the source
// can be handed to another Reader (Reset) without two goroutines reading it.
func (z *Reader) stopPipeline(join bool) {
	if pl := z.pipe; pl != nil {
		z.cleanup.Stop()
		pl.shutdown()
		z.pipe = nil
		if join && pl.splitDone != nil {
			<-pl.splitDone
		}
	}
	z.par = nil
}

// Close releases the goroutines of a parallel Reader; Read fails afterwards. A
// serial Reader has nothing to release. Close waits for the goroutine that reads
// the source, so no read of the source is under way once it returns: if the
// source's Read blocks, so does Close, until that Read returns.
func (z *Reader) Close() error {
	z.stopPipeline(true)
	z.try = false
	z.err = ErrReaderClosed
	return nil
}

func validHeader(b []byte) bool {
	return len(b) >= 4 && b[0] == 'B' && b[1] == 'Z' && b[2] == 'h' && b[3] >= '1' && b[3] <= '9'
}

func (s *parState) take() *seg {
	return <-s.pl.out // nil once the pipeline has closed the channel
}

// parRead is Read for the parallel pipeline.
func (z *Reader) parRead(p []byte) (int, error) {
	s := z.par
	for {
		if z.err != nil {
			z.stopPipeline(false)
			return 0, z.err
		}
		if s.cur != nil {
			c := s.cur.ctx
			if s.off < c.n {
				n := copy(p, c.out[s.off:c.n])
				s.off += n
				return n, nil
			}
			n := c.r.emit(p)
			if n > 0 {
				c.r.crc = crcUpdate(c.r.crc, p[:n])
				return n, nil
			}
			if len(p) == 0 {
				return 0, nil
			}
			if c.r.crc != c.r.wantCRC {
				z.err = StructuralError("block checksum mismatch")
				continue
			}
			s.pl.free <- c
			s.cur = nil
		}
		z.parAdvance()
		if z.par == nil && z.err == nil {
			return z.Read(p)
		}
	}
}

// parAdvance examines the next segment: it either chains it (setting s.cur, or
// moving across an end-of-stream), or ends parallel mode.
func (z *Reader) parAdvance() {
	s := z.par
	if s.nseg >= parTinyAfter && s.nbytes/int64(s.nseg) < parTinyBytes {
		// Many tiny segments (concatenated tiny streams, blocks of a few bytes):
		// the hand-offs cost more than the decoding they would spread. Nothing is
		// being delivered here, so the serial decoder can take over at s.pos.
		z.parFallback()
		return
	}
	it := s.take()
	s.it = it
	if it != nil {
		s.nseg++
		s.nbytes += int64(it.n)
	}
	switch {
	case it == nil:
	case s.stage == 0:
		if it.kind == segPre && validHeader(it.buf) {
			s.blockSize = 100000 * int(it.buf[3]-'0')
			s.pos, s.stage = 32, 1
			s.prev, s.it = it, nil
			z.fileCRC = 0
			return
		}
	case it.kind == segBlock && 8*uint64(it.start)+uint64(it.off) == s.pos:
		<-it.done
		if it.ok && it.ctx.r.nBlock <= s.blockSize {
			z.fileCRC = combineCRC(z.fileCRC, it.ctx.r.wantCRC)
			s.pos = 8*uint64(it.start) + it.end
			s.cur, s.off, s.prev, s.it = it, 0, it, nil
			return
		}
	case it.kind == segFinal && 8*uint64(it.start)+uint64(it.off) == s.pos:
		if z.parFinal(it) {
			return
		}
	}
	z.parFallback()
}

// bitsAt reads n bits of buf starting at bit.
func bitsAt(buf []byte, bit, n int) uint32 {
	var v uint32
	for i := bit; i < bit+n; i++ {
		v = v<<1 | uint32(buf[i>>3]>>(7-i&7))&1
	}
	return v
}

// parFinal handles an end-of-stream magic at the expected position. It reports
// false to leave the case to the serial decoder.
func (z *Reader) parFinal(it *seg) bool {
	s := z.par
	crcAt := int(it.off) + 48
	endByte := (crcAt + 32 + 7) / 8 // the stream ends on a byte boundary
	if endByte > len(it.buf) || bitsAt(it.buf, crcAt, 32) != z.fileCRC {
		return false
	}
	if it.last && it.err == io.EOF && endByte == it.n {
		z.err = io.EOF
		return true
	}
	if z.single {
		// Bytes follow, or the source failed here, or its end is not known yet: the
		// serial decoder tells them apart.
		return false
	}
	if endByte+4 > len(it.buf) || !validHeader(it.buf[endByte:]) {
		return false
	}
	s.pos = 8*(uint64(it.start)+uint64(endByte)) + 32
	s.blockSize = 100000 * int(it.buf[endByte+3]-'0')
	s.prev, s.it = it, nil
	z.fileCRC = 0
	return true
}

// parFallback ends parallel mode: the Reader becomes the serial decoder, positioned
// at bit s.pos, reading the same bytes the pipeline holds and then the rest of the
// source through it.
func (z *Reader) parFallback() {
	s := z.par
	z.par = nil
	s.pl.giveUp()
	pos := uint64(0)
	if s.stage > 0 {
		pos = s.pos
	}
	r := &segReader{pl: s.pl}
	for _, it := range [...]*seg{s.prev, s.it} {
		if it == nil {
			continue
		}
		if lo := int64(pos/8) - it.start; lo < int64(it.n) {
			r.pieces = append(r.pieces, it.buf[max(lo, 0):it.n])
		}
		if it.last {
			r.err = it.err
		}
	}
	z.src, z.srcErr = r, nil
	z.pos, z.end, z.acc, z.nacc = 0, 0, 0, 0
	z.inBlock = false
	z.started = s.stage > 0
	if z.started {
		z.blockSize = s.blockSize
		if z.blockSize > len(z.tt) {
			z.tt = make([]uint32, z.blockSize)
		}
	}
	if pos%8 != 0 {
		z.bits(uint(pos % 8))
	}
}

// segReader feeds the serial decoder after a fallback: the bytes the consumer
// already holds, then the rest of the pipeline's segments, then its end.
type segReader struct {
	pieces [][]byte
	pl     *pipeline
	err    error
}

func (r *segReader) Read(p []byte) (int, error) {
	for len(r.pieces) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		s, ok := <-r.pl.out
		if !ok {
			r.err = io.ErrClosedPipe
			continue
		}
		if s.n > 0 {
			r.pieces = append(r.pieces, s.buf[:s.n])
		}
		if s.last {
			r.err = s.err
		}
	}
	n := copy(p, r.pieces[0])
	if r.pieces[0] = r.pieces[0][n:]; len(r.pieces[0]) == 0 {
		r.pieces = r.pieces[1:]
	}
	return n, nil
}
