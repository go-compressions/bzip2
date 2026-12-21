// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import "bytes"

// The parallel encoder.
//
// A block is independent of every other: its own BWT, its own tables, its own
// CRC. The only thing that couples blocks is the bit stream, because a block
// does not end on a byte boundary. So each block is compressed by a worker into
// a private bit buffer (whole bytes plus up to seven pending bits), and the
// results are appended to the real stream IN ORDER. Re-aligning a block's bits
// is a shift, not a re-encode, so the output is byte-for-byte the serial one.
//
// The per-block encoder (writeBlock) is used as it is: this file knows nothing
// about how a block is coded.

// encCtx is one worker's state: its own block encoder over its own buffer.
type encCtx struct {
	w     *Writer // used only for writeBlock: sorter, symbol buffer, bit writer
	out   bytes.Buffer
	block []byte // the block being compressed, same capacity as the Writer's
	crc   uint32
	done  chan struct{}
}

func (c *encCtx) run() {
	c.w.writeBlock(c.block, c.crc)
	c.w.bw.drain()
	close(c.done)
}

// encPool bounds the blocks in flight and keeps them in order.
type encPool struct {
	n       int
	created int
	free    []*encCtx
	pend    []*encCtx // oldest first
}

// setConcurrency selects the parallel path for n > 1.
func (z *Writer) setConcurrency(n int) {
	z.par = nil
	if n > 1 {
		z.par = &encPool{n: n}
	}
}

// getCtx returns a context for the next block: a recycled one, a new one while
// fewer than n exist, else the oldest in-flight one once it is finished and
// written out.
func (z *Writer) getCtx() *encCtx {
	p := z.par
	if k := len(p.free); k > 0 {
		c := p.free[k-1]
		p.free = p.free[:k-1]
		return c
	}
	if p.created < p.n {
		p.created++
		c := &encCtx{block: make([]byte, 0, z.level*100000)}
		c.w = &Writer{bw: newBitWriter(&c.out)}
		return c
	}
	return z.finishOldest()
}

// finishOldest waits for the oldest block and appends its bits to the stream.
func (z *Writer) finishOldest() *encCtx {
	p := z.par
	c := p.pend[0]
	p.pend = p.pend[1:]
	<-c.done
	z.bw.appendBits(c.out.Bytes(), c.w.bw.acc, c.w.bw.n)
	c.out.Reset()
	c.w.bw.acc, c.w.bw.n = 0, 0
	return c
}

// flushBlockParallel is flushBlock for n > 1: it hands the full block to a
// worker and goes on filling a fresh buffer.
func (z *Writer) flushBlockParallel() error {
	z.streamCRC = combineCRC(z.streamCRC, z.blockCRC)
	c := z.getCtx()
	c.block, z.block = z.block, c.block[:0]
	c.crc = z.blockCRC
	c.done = make(chan struct{})
	go c.run()
	z.par.pend = append(z.par.pend, c)
	z.blockCRC = 0
	z.wroteAny = true
	return z.bw.err
}

// finishAll writes out every block still in flight, in order.
func (z *Writer) finishAll() {
	for len(z.par.pend) > 0 {
		z.finishOldest()
	}
}

// appendBits appends data (whole bytes) and then the low n (< 8) bits of acc.
// When the stream is byte-aligned the bytes go straight to the writer.
func (b *bitWriter) appendBits(data []byte, acc uint64, n uint) {
	if b.err != nil {
		return
	}
	if b.n == 0 {
		b.drain()
		if b.err == nil {
			_, b.err = b.w.Write(data)
		}
	} else {
		for _, c := range data {
			b.writeBits(8, uint64(c))
		}
	}
	b.writeBits(n, acc)
}
