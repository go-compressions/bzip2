// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"io"
	"math/rand/v2"
	"runtime"
	"testing"
	"testing/iotest"
	"time"
)

// decodeStats decodes stream with the given concurrency and reports the output,
// the wall time and the bytes allocated.
func decodeStats(t testing.TB, stream []byte, conc int) (out []byte, d time.Duration, alloc uint64) {
	t.Helper()
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	start := time.Now()
	r := NewReaderOptions(bytes.NewReader(stream), WithConcurrency(conc))
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	d = time.Since(start)
	runtime.ReadMemStats(&m1)
	return out, d, m1.TotalAlloc - m0.TotalAlloc
}

// TestParallelManyTinyStreams is the regression test for the splitter that
// copied its buffered tail at every magic: concatenated tiny streams must cost
// the parallel decoder about what they cost the serial one, in memory and time.
func TestParallelManyTinyStreams(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plain []byte
		count int
	}{
		{"one-byte streams", text(1, 7), 56680},
		{"1KB streams", text(1000, 8), 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := bytes.Repeat(encodeWith(t, tc.plain, 1, 1), tc.count)
			want := bytes.Repeat(tc.plain, tc.count)
			sOut, sTime, sAlloc := decodeStats(t, stream, 1)
			if !bytes.Equal(sOut, want) {
				t.Fatal("the serial output is wrong")
			}
			bestP := time.Duration(1 << 62)
			var pAlloc uint64
			for range 3 {
				pOut, pTime, a := decodeStats(t, stream, 4)
				if !bytes.Equal(pOut, want) {
					t.Fatal("the parallel output differs from the serial one")
				}
				bestP = min(bestP, pTime)
				pAlloc = max(pAlloc, a)
			}
			// Before the fix: 12452 MiB and 2143 MiB against 3 and 0.
			t.Logf("serial %v, %d MiB; parallel %v, %d MiB", sTime, sAlloc>>20, bestP, pAlloc>>20)
			if pAlloc > sAlloc+96<<20 {
				t.Errorf("parallel allocated %d MiB, serial %d MiB", pAlloc>>20, sAlloc>>20)
			}
			if bestP > 2*sTime+250*time.Millisecond {
				t.Errorf("parallel %v, serial %v", bestP, sTime)
			}
		})
	}
}

// TestParallelTinyFallbackSwitches asserts the fallback itself, on both sides
// of its condition: many tiny segments end parallel mode, a few big ones do not.
func TestParallelTinyFallbackSwitches(t *testing.T) {
	tiny := bytes.Repeat(encodeWith(t, text(1000, 8), 1, 1), 4096)
	r := NewReaderOptions(bytes.NewReader(tiny), WithConcurrency(4))
	defer r.Close()
	if _, err := io.ReadFull(r, make([]byte, 1000*400)); err != nil {
		t.Fatal(err)
	}
	if r.par != nil {
		t.Error("still parallel after 400 tiny streams")
	}
	rest, err := io.ReadAll(r)
	if err != nil || len(rest) != 1000*(4096-400) {
		t.Fatalf("rest: %d bytes, %v", len(rest), err)
	}

	// Segments of at least parTinyBytes on average keep the parallel path, even
	// past parTinyAfter of them.
	noise := make([]byte, 2*parTinyBytes)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range noise {
		noise[i] = byte(rng.Uint32())
	}
	big := bytes.Repeat(encodeWith(t, noise, 1, 1), 2*parTinyAfter)
	r2 := NewReaderOptions(bytes.NewReader(big), WithConcurrency(4))
	defer r2.Close()
	if _, err := io.ReadFull(r2, make([]byte, 2*parTinyBytes*(parTinyAfter+8))); err != nil {
		t.Fatal(err)
	}
	if r2.par == nil {
		t.Error("left parallel mode on segments that are not tiny")
	}
}

// TestParallelPassthroughShortReads is the regression test for the fallback
// path allocating a full buffer per Read: a one-byte reader over many small
// streams must cost the parallel decoder about what it costs the serial one.
func TestParallelPassthroughShortReads(t *testing.T) {
	plain := text(1000, 8)
	stream := bytes.Repeat(encodeWith(t, plain, 1, 1), 1400)
	want := bytes.Repeat(plain, 1400)
	stats := func(conc int) (alloc uint64) {
		runtime.GC()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		r := NewReaderOptions(iotest.OneByteReader(bytes.NewReader(stream)), WithConcurrency(conc))
		out, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(out, want) {
			t.Fatalf("concurrency %d: %d bytes, %v", conc, len(out), err)
		}
		r.Close()
		runtime.ReadMemStats(&m1)
		return m1.TotalAlloc - m0.TotalAlloc
	}
	s, p := stats(1), stats(4)
	t.Logf("serial %d MiB, parallel %d MiB", s>>20, p>>20)
	if p > s+64<<20 {
		t.Errorf("parallel allocated %d MiB, serial %d MiB", p>>20, s>>20)
	}
}

// zeroReader never makes progress.
type zeroReader struct{ n int }

func (z *zeroReader) Read([]byte) (int, error) { z.n++; return 0, nil }

func TestParallelPassthrough(t *testing.T) {
	// A source that ends: the rest of it is forwarded, the last segment ends it.
	pl := barePipeline()
	pl.out = make(chan *seg, 64)
	close(pl.skipc)
	data := text(3*splitChunk+5, 3)
	pl.split(bytes.NewReader(data[10:]), data[:10])
	var got []byte
	var last *seg
	for s := range pl.out {
		if s.kind != segCont {
			t.Fatalf("kind %v", s.kind)
		}
		got = append(got, s.buf[:s.n]...)
		last = s
	}
	if !bytes.Equal(got, data) || last == nil || !last.last || last.err != io.EOF {
		t.Fatalf("forwarded %d of %d bytes, last %+v", len(got), len(data), last)
	}

	// A source that never makes progress is refused.
	pl = barePipeline()
	pl.out = make(chan *seg, 4)
	zr := &zeroReader{}
	pl.passthrough(zr, nil, 0, nil)
	s := <-pl.out
	if s.err != io.ErrNoProgress || !s.last || zr.n != 100 {
		t.Fatalf("got %+v after %d reads", s, zr.n)
	}

	// The pipeline is stopped: both sends give up.
	pl = barePipeline()
	close(pl.stop)
	pl.passthrough(bytes.NewReader(nil), []byte("x"), 0, nil)
	pl.passthrough(bytes.NewReader(nil), nil, 0, io.EOF)
}

// blockingSource gives a valid stream, then blocks in Read until released.
type blockingSource struct {
	r       *bytes.Reader
	entered chan struct{}
	release chan struct{}
	once    bool
}

func (b *blockingSource) Read(p []byte) (int, error) {
	if n, _ := b.r.Read(p); n > 0 {
		return n, nil
	}
	if !b.once {
		b.once = true
		close(b.entered)
	}
	<-b.release
	return 0, io.EOF
}

// TestParallelCloseWaitsForTheSource: Close (and Reset) must not return while the
// goroutine reading the source is still inside Read.
func TestParallelCloseWaitsForTheSource(t *testing.T) {
	withKnobs(t, 0, 1<<20)
	// Several blocks: the first one is delivered once the next magic is seen,
	// while the splitter goes on to block in Read at the end of the data.
	stream := encodeWith(t, text(450000, 5), 1, 1)
	for _, how := range []string{"close", "reset"} {
		t.Run(how, func(t *testing.T) {
			src := &blockingSource{r: bytes.NewReader(stream), entered: make(chan struct{}), release: make(chan struct{})}
			r := NewReaderOptions(src, WithConcurrency(2))
			if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
				t.Fatal(err)
			}
			<-src.entered
			done := make(chan struct{})
			go func() {
				if how == "close" {
					_ = r.Close()
				} else {
					r.Reset(bytes.NewReader(stream))
				}
				close(done)
			}()
			select {
			case <-done:
				t.Fatalf("%s returned while the source was still being read", how)
			case <-time.After(100 * time.Millisecond):
			}
			close(src.release)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s never returned", how)
			}
		})
	}
}

func TestConcurrencyIsCapped(t *testing.T) {
	if c := newConfig([]Option{WithConcurrency(1000)}); c.concurrency != MaxConcurrency {
		t.Fatalf("got %d", c.concurrency)
	}
	if c := newConfig([]Option{WithConcurrency(3)}); c.concurrency != 3 {
		t.Fatalf("got %d", c.concurrency)
	}
	if c := newConfig(nil); c.concurrency < 1 || c.concurrency > MaxConcurrency {
		t.Fatalf("default %d", c.concurrency)
	}
	r := NewReaderOptions(bytes.NewReader(nil), WithConcurrency(100000))
	if r.workers != MaxConcurrency {
		t.Fatalf("reader workers %d", r.workers)
	}
}
