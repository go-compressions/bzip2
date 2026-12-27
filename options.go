// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"io"
	"runtime"
)

// MaxConcurrency is the largest number of blocks processed at the same time:
// WithConcurrency and the GOMAXPROCS default are capped at it.
const MaxConcurrency = 64

// An Option configures NewWriterOptions or NewReaderOptions.
type Option func(*config)

type config struct {
	level       int
	concurrency int
	single      bool
}

// WithLevel sets the block size of a Writer, level*100 KiB for level in 1..9.
// A Reader ignores it: the level is in the stream.
func WithLevel(level int) Option { return func(c *config) { c.level = level } }

// WithConcurrency sets how many blocks are processed at the same time.
//
// The default, and any n below 1, is runtime.GOMAXPROCS(0). An n of 1 is the
// serial code path: no goroutine is started.
//
// A Writer's output is BYTE-IDENTICAL for every n: blocks are compressed
// concurrently and written in order. A Reader's output and errors are identical
// too: the parallel decoder falls back to the serial one whenever it cannot
// prove that it found the blocks the serial decoder would have found.
//
// More blocks in flight cost memory; see the README for the formula. An n above
// MaxConcurrency (64) is lowered to it, so that neither a caller's mistake nor a
// host with hundreds of cores can ask for gigabytes.
func WithConcurrency(n int) Option { return func(c *config) { c.concurrency = n } }

// WithSingleStream makes a Reader accept exactly one bzip2 stream. By default
// concatenated streams are read as one, as the bzip2 program does; with this
// option anything after the end of the first stream, another stream included, is
// a StructuralError, returned once the first stream's data has been read.
//
// It is for containers whose payload is one stream: a consumer that stops at the
// end of the first stream and one that reads them all would otherwise see
// different data in the same file. Reset keeps the option. A Writer ignores it.
func WithSingleStream() Option { return func(c *config) { c.single = true } }

func newConfig(opts []Option) config {
	c := config{level: DefaultLevel}
	for _, o := range opts {
		o(&c)
	}
	if c.concurrency < 1 {
		c.concurrency = runtime.GOMAXPROCS(0)
	}
	c.concurrency = min(c.concurrency, MaxConcurrency)
	return c
}

// NewWriterOptions returns a Writer configured by opts. It fails if the level is
// outside 1..9.
func NewWriterOptions(w io.Writer, opts ...Option) (*Writer, error) {
	c := newConfig(opts)
	z, err := NewWriterLevel(w, c.level)
	if err != nil {
		return nil, err
	}
	z.setConcurrency(c.concurrency)
	return z, nil
}

// NewReaderOptions returns a Reader configured by opts.
func NewReaderOptions(r io.Reader, opts ...Option) *Reader {
	c := newConfig(opts)
	z := &Reader{workers: c.concurrency, single: c.single}
	z.Reset(r)
	return z
}
