// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// checkAgainstOracle asserts that the production transform of s has the oracle's
// column and a row that the inverse transform turns back into s.
//
// The column is fully determined (equal rotations have equal last bytes), so it
// must be byte-identical; origPtr may legitimately differ on a periodic block, so
// it is checked by inverting instead.
func checkAgainstOracle(t testing.TB, s []byte) {
	t.Helper()
	got, ptr := transform(s)
	want, _ := transformDoubling(s)
	if !bytes.Equal(got, want) {
		t.Fatalf("column differs for %q:\n got %q\nwant %q", s, got, want)
	}
	if len(s) > 0 && !bytes.Equal(inverse(got, ptr), s) {
		t.Fatalf("origPtr %d does not invert %q", ptr, s)
	}
}

// TestTransformExhaustiveSmall tries EVERY string over a 2-letter alphabet up to
// length 14, a 3-letter alphabet up to length 8 and a 4-letter one up to length 6: all the short periods, all the
// borders, every Lyndon-power shape.
func TestTransformExhaustiveSmall(t *testing.T) {
	for _, c := range []struct{ alpha, maxLen int }{{2, 14}, {3, 8}, {4, 6}} {
		for n := 0; n <= c.maxLen; n++ {
			total := 1
			for range n {
				total *= c.alpha
			}
			s := make([]byte, n)
			for v := range total {
				x := v
				for i := range s {
					s[i] = byte('a' + x%c.alpha)
					x /= c.alpha
				}
				checkAgainstOracle(t, s)
			}
		}
	}
}

// worstCases are the inputs on which a bounded-work block sort has to give up on
// its fast path: equal bytes, short periods, Fibonacci words, a long repeat with a
// single different byte.
func worstCases(n int) map[string][]byte {
	m := map[string][]byte{
		"equal":   bytes.Repeat([]byte{'x'}, n),
		"period2": bytes.Repeat([]byte("ab"), n/2),
		"period7": bytes.Repeat([]byte("abcdefg"), n/7+1)[:n],
		"period255": func() []byte {
			p := make([]byte, 255)
			for i := range p {
				p[i] = byte(i)
			}
			return bytes.Repeat(p, n/255+1)[:n]
		}(),
		"onediff": func() []byte {
			b := bytes.Repeat([]byte{'a'}, n)
			b[n-1] = 'b'
			return b
		}(),
		"onediffMid": func() []byte {
			b := bytes.Repeat([]byte{'a'}, n)
			b[n/2] = 'b'
			return b
		}(),
	}
	a, b := []byte("a"), []byte("ab")
	for len(b) < n {
		a, b = b, append(append([]byte(nil), b...), a...)
	}
	m["fibonacci"] = b[:n]
	return m
}

func TestTransformWorstCases(t *testing.T) {
	for _, n := range []int{1, 2, 3, 5, 64, 1000, 4096} {
		for name, s := range worstCases(n) {
			t.Run(name, func(t *testing.T) { checkAgainstOracle(t, s) })
		}
	}
}

func TestTransformRandomAgainstOracle(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		n := 1 + r.IntN(3000)
		alpha := 1 + r.IntN(8)
		s := make([]byte, n)
		for i := range s {
			s[i] = byte(r.IntN(alpha))
		}
		// Splice in a repeat, so there are long borders.
		if n > 20 && r.IntN(2) == 0 {
			l := 1 + r.IntN(n/2)
			copy(s[n-l:], s[:l])
		}
		checkAgainstOracle(t, s)
	}
}

// TestLeastRotation checks the minimal-rotation scan against brute force.
func TestLeastRotation(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 2000 {
		n := 1 + r.IntN(40)
		s := make([]byte, n)
		for i := range s {
			s[i] = byte(r.IntN(3))
		}
		best := 0
		for i := 1; i < n; i++ {
			if bytes.Compare(append(append([]byte(nil), s[i:]...), s[:i]...),
				append(append([]byte(nil), s[best:]...), s[:best]...)) < 0 {
				best = i
			}
		}
		got := leastRotation(s)
		a := append(append([]byte(nil), s[got:]...), s[:got]...)
		b := append(append([]byte(nil), s[best:]...), s[:best]...)
		if !bytes.Equal(a, b) {
			t.Fatalf("%v: leastRotation %d gives %v, want the rotation %v", s, got, a, b)
		}
	}
}

// FuzzTransform fuzzes the production sort against the doubling oracle.
func FuzzTransform(f *testing.F) {
	for _, s := range []string{"", "a", "banana", "mississippi", "abababab", "aaaa", "abaabaab"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, s []byte) {
		if len(s) > 1<<14 {
			t.Skip()
		}
		checkAgainstOracle(t, s)
	})
}

// TestSorterReuse: one sorter, blocks of falling and rising sizes, equal results.
func TestSorterReuse(t *testing.T) {
	var sorter blockSorter
	r := rand.New(rand.NewPCG(5, 6))
	for _, n := range []int{5000, 10, 7000, 1, 0, 300} {
		s := make([]byte, n)
		for i := range s {
			s[i] = byte(r.IntN(5))
		}
		got, ptr := sorter.transform(s)
		want, _ := transformDoubling(s)
		if !bytes.Equal(got, want) {
			t.Fatalf("n=%d: reused sorter differs", n)
		}
		if n > 0 && !bytes.Equal(inverse(got, ptr), s) {
			t.Fatalf("n=%d: bad origPtr", n)
		}
	}
}
