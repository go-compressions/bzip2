// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type callCounter struct{ calls int }

func (c *callCounter) Write(p []byte) (int, error) {
	c.calls++
	return len(p), nil
}

// Once a write has failed, appendBits must neither touch the writer again nor
// replace the first error.
func TestAppendBitsAfterAnErrorWritesNothing(t *testing.T) {
	first := errors.New("first failure")
	for _, aligned := range []bool{true, false} {
		w := &callCounter{}
		b := newBitWriter(w)
		if !aligned {
			b.writeBits(3, 5)
		}
		b.err = first
		b.appendBits([]byte{1, 2, 3}, 0, 0)
		b.appendBits([]byte{1, 2, 3}, 3, 3)
		if w.calls != 0 {
			t.Fatalf("aligned=%v: %d writes after an error", aligned, w.calls)
		}
		if b.err != first {
			t.Fatalf("aligned=%v: error replaced by %v", aligned, b.err)
		}
	}
}

// An end-of-stream magic with a matching CRC, ending exactly where the input
// ends, finishes the stream in parFinal itself; without that branch parFinal
// would reject it (no header follows) and the Reader would fall back.
func TestParFinalAcceptsTheEndOfTheInput(t *testing.T) {
	z := &Reader{par: &parState{}}
	buf := []byte{0x17, 0x72, 0x45, 0x38, 0x50, 0x90, 0, 0, 0, 0}
	it := &seg{buf: buf, n: len(buf), last: true, err: io.EOF}
	if !z.parFinal(it) {
		t.Fatal("parFinal refused the end of the input")
	}
	if z.err != io.EOF {
		t.Fatalf("err = %v, want EOF", z.err)
	}
}

// A well-formed stream that ends where the input ends is finished by the
// parallel pipeline itself: the Reader must still be parallel at EOF, which is
// how it differs from falling back to the serial decoder for the last bytes.
func TestParallelDecoderFinishesWithoutFallingBack(t *testing.T) {
	data := text(1<<20, 7)
	s := encodeWith(t, data, 1, 1)
	r := NewReaderOptions(bytes.NewReader(s), WithConcurrency(3))
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read: err=%v equal=%v", err, bytes.Equal(got, data))
	}
	if _, fell := r.src.(*segReader); fell {
		t.Fatal("the parallel pipeline fell back to the serial decoder on a valid stream")
	}
}
