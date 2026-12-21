// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"io"
	"runtime"
)

// An Option configures NewWriterOptions or NewReaderOptions.
type Option func(*config)

type config struct {
	level       int
	concurrency int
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
// More blocks in flight cost memory; see the README for the formula.
func WithConcurrency(n int) Option { return func(c *config) { c.concurrency = n } }

func newConfig(opts []Option) config {
	c := config{level: DefaultLevel}
	for _, o := range opts {
		o(&c)
	}
	if c.concurrency < 1 {
		c.concurrency = runtime.GOMAXPROCS(0)
	}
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
	z := &Reader{workers: c.concurrency}
	z.Reset(r)
	return z
}
