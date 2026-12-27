// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"
)

const afterTheEnd = StructuralError("data after the end of the stream")

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// TestSingleStream: with the option the first stream is delivered whole, and any
// byte behind it is an error; the serial and the parallel decoder agree.
func TestSingleStream(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	plain := text(450000, 31)
	one := encodeWith(t, plain, 1, 1) // several blocks
	small := encodeWith(t, text(5000, 32), 9, 1)
	empty := encodeWith(t, nil, 9, 1)
	for _, tc := range []struct {
		name   string
		stream []byte
		want   []byte
		err    error
	}{
		{"alone", one, plain, nil},
		{"alone, empty", empty, nil, nil},
		{"two streams", cat(one, small), plain, afterTheEnd},
		{"an empty stream behind", cat(one, empty), plain, afterTheEnd},
		{"behind an empty stream", cat(empty, one), nil, afterTheEnd},
		{"one byte", cat(one, []byte("x")), plain, afterTheEnd},
		{"one zero", cat(one, []byte{0}), plain, afterTheEnd},
		{"BZ", cat(one, []byte("BZ")), plain, afterTheEnd},
		{"a header", cat(one, []byte("BZh9")), plain, afterTheEnd},
		{"zeros", cat(one, make([]byte, 700)), plain, afterTheEnd},
		{"more than a buffer", cat(one, make([]byte, 3*inBufSize)), plain, afterTheEnd},
		{"nothing", nil, nil, io.ErrUnexpectedEOF},
	} {
		for _, workers := range []int{1, 2, 3, 8} {
			r := NewReaderOptions(bytes.NewReader(tc.stream), WithSingleStream(), WithConcurrency(workers))
			got, err := io.ReadAll(r)
			if !bytes.Equal(got, tc.want) || err != tc.err {
				t.Errorf("%s, workers %d: %d bytes, %v; want %d bytes, %v", tc.name, workers, len(got), err, len(tc.want), tc.err)
			}
			_ = r.Close()
		}
	}
}

// TestSingleStreamStaysParallel: the option does not cost a valid stream its
// parallel decoder.
func TestSingleStreamStaysParallel(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	plain := text(450000, 33)
	r := NewReaderOptions(bytes.NewReader(encodeWith(t, plain, 1, 1)), WithSingleStream(), WithConcurrency(3))
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	if _, fell := r.src.(*segReader); fell {
		t.Fatal("fell back to the serial decoder on a valid stream")
	}
}

// TestSingleStreamSourceErrors: a source that fails right behind the stream is
// reported with its own error, not as data after the end; bytes that come before
// the failure are data after the end. The end of the stream is found whatever the
// size of the source's reads.
func TestSingleStreamSourceErrors(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	plain := text(250000, 34)
	s := encodeWith(t, plain, 1, 1)
	boom := errors.New("boom")
	for _, tc := range []struct {
		name string
		mk   func() io.Reader
		err  error
	}{
		{"error after the stream", func() io.Reader { return thenFail(s, boom) }, boom},
		{"error with the last bytes", func() io.Reader { return iotest.DataErrReader(thenFail(s, boom)) }, boom},
		{"stall after the stream", func() io.Reader { return &stalls{data: s} }, io.ErrNoProgress},
		{"a byte, then an error", func() io.Reader { return thenFail(cat(s, []byte("x")), boom) }, afterTheEnd},
		{"one byte at a time", func() io.Reader { return iotest.OneByteReader(bytes.NewReader(s)) }, nil},
		{"one byte at a time, one too many", func() io.Reader { return iotest.OneByteReader(bytes.NewReader(cat(s, []byte("B")))) }, afterTheEnd},
		{"the tail in its own read", func() io.Reader {
			return io.MultiReader(bytes.NewReader(s), bytes.NewReader(s))
		}, afterTheEnd},
	} {
		for _, workers := range []int{1, 3} {
			r := NewReaderOptions(tc.mk(), WithSingleStream(), WithConcurrency(workers))
			got, err := io.ReadAll(r)
			if !bytes.Equal(got, plain) || err != tc.err {
				t.Errorf("%s, workers %d: %d bytes, %v; want %d bytes, %v", tc.name, workers, len(got), err, len(plain), tc.err)
			}
			_ = r.Close()
		}
	}
}

// TestSingleStreamSurvivesReset: Reset keeps the option, as it keeps the
// concurrency, and a Reader without it still reads concatenated streams.
func TestSingleStreamSurvivesReset(t *testing.T) {
	withKnobs(t, 0, 4<<20)
	plain := text(150000, 35)
	s := encodeWith(t, plain, 1, 1)
	for _, workers := range []int{1, 3} {
		r := NewReaderOptions(bytes.NewReader(s), WithSingleStream(), WithConcurrency(workers))
		for range 2 {
			r.Reset(bytes.NewReader(cat(s, s)))
			if got, err := io.ReadAll(r); err != afterTheEnd || !bytes.Equal(got, plain) {
				t.Errorf("workers %d, after Reset: %d bytes, %v", workers, len(got), err)
			}
		}
		_ = r.Close()
		r = NewReaderOptions(bytes.NewReader(cat(s, s)), WithConcurrency(workers))
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, cat(plain, plain)) {
			t.Errorf("workers %d, without the option: %d bytes, %v", workers, len(got), err)
		}
		_ = r.Close()
	}
}

// FuzzSingleStream: on any input the parallel and the serial decoder agree with
// the option too, and the option only ever cuts: its output is a prefix of the
// default Reader's, and an input it accepts is one the default accepts, with the
// same bytes.
func FuzzSingleStream(f *testing.F) {
	s := encodeWith(f, text(120000, 36), 1, 1)
	empty := encodeWith(f, nil, 9, 1)
	f.Add(s, uint8(0))
	f.Add(cat(s, s), uint8(2))
	f.Add(cat(s, []byte("B")), uint8(1))
	f.Add(cat(empty, empty), uint8(3))
	f.Add(s[:len(s)/2], uint8(4))
	f.Fuzz(func(t *testing.T, data []byte, cfg uint8) {
		maxSeg := 4 << 20
		if cfg&1 == 1 {
			maxSeg = 30 + int(cfg)
		}
		withKnobs(t, 0, maxSeg)
		workers := 2 + int(cfg>>1)%7
		want, wantErr := io.ReadAll(NewReaderOptions(bytes.NewReader(data), WithSingleStream(), WithConcurrency(1)))
		r := NewReaderOptions(bytes.NewReader(data), WithSingleStream(), WithConcurrency(workers))
		got, gotErr := io.ReadAll(r)
		_ = r.Close()
		if !bytes.Equal(got, want) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("workers %d, max segment %d: parallel %d bytes, %v; serial %d bytes, %v",
				workers, maxSeg, len(got), gotErr, len(want), wantErr)
		}
		all, allErr := io.ReadAll(NewReaderOptions(bytes.NewReader(data), WithConcurrency(1)))
		if !bytes.HasPrefix(all, want) {
			t.Fatalf("%d bytes that are not a prefix of the default Reader's %d", len(want), len(all))
		}
		if wantErr == nil && (allErr != nil || len(all) != len(want)) {
			t.Fatalf("accepted %d bytes; the default Reader gives %d bytes, %v", len(want), len(all), allErr)
		}
	})
}
