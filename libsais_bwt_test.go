// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

// transformGather is the path before the direct BWT construction, kept as the
// differential oracle: a full suffix array from SA-IS, then a gather of the column.
func transformGather(s []byte) (out []byte, origPtr int) {
	n := len(s)
	out = make([]byte, n)
	if n == 0 {
		return out, 0
	}
	rot := make([]byte, n)
	sa := make([]int32, n)
	tmp := make([]int32, 2*256)
	r := leastRotation(s)
	copy(rot, s[r:])
	copy(rot[n-r:], s[:r])
	sais_8_32(rot, 256, sa, tmp)
	home := int32(0)
	if r != 0 {
		home = int32(n - r)
	}
	last := rot[n-1]
	for i, p := range sa {
		if p == home {
			origPtr = i
		}
		if p == 0 {
			out[i] = last
		} else {
			out[i] = rot[p-1]
		}
	}
	return out, origPtr
}

// checkDirectBWT asserts that the direct construction gives the SAME column AND
// the same row as the gather path (they share the suffix order, so even a
// periodic block must agree on the row).
func checkDirectBWT(t testing.TB, s []byte) {
	t.Helper()
	got, gp := transform(s)
	want, wp := transformGather(s)
	if !bytes.Equal(got, want) || gp != wp {
		t.Fatalf("direct BWT differs for len %d (ptr %d vs %d): %.40q", len(s), gp, wp, s)
	}
}

func TestDirectBWTExhaustive(t *testing.T) {
	for _, c := range []struct{ alpha, maxLen int }{{2, 16}, {3, 10}, {4, 7}} {
		for n := 0; n <= c.maxLen; n++ {
			total := 1
			for range n {
				total *= c.alpha
			}
			s := make([]byte, n)
			for v := range total {
				x := v
				for i := range s {
					s[i] = byte(x % c.alpha) // includes byte 0 and, below, 255
					x /= c.alpha
				}
				checkDirectBWT(t, s)
			}
		}
	}
}

func TestDirectBWTRandomAndShaped(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for iter := 0; iter < 3000; iter++ {
		n := 1 + rng.IntN(3000)
		alpha := 1 + rng.IntN(256)
		s := make([]byte, n)
		for i := range s {
			s[i] = byte(rng.IntN(alpha))
			if rng.IntN(50) == 0 {
				s[i] = 255
			}
		}
		if iter%3 == 0 { // repetitive: forces the recursion
			p := 1 + rng.IntN(40)
			for i := p; i < n; i++ {
				s[i] = s[i-p]
				if rng.IntN(200) == 0 {
					s[i] = byte(rng.IntN(alpha))
				}
			}
		}
		checkDirectBWT(t, s)
	}
	for name, s := range worstCases(100000) {
		t.Run(name, func(t *testing.T) { checkDirectBWT(t, s) })
	}
}

func TestDirectBWTMaxBlock(t *testing.T) {
	if testing.Short() {
		t.Skip("large block")
	}
	rng := rand.New(rand.NewPCG(3, 5))
	s := make([]byte, 900000)
	for i := range s {
		s[i] = byte(rng.IntN(4))
	}
	checkDirectBWT(t, s)
	for i := range s {
		s[i] = 0
	}
	checkDirectBWT(t, s)
}

func TestDirectBWTCorpus(t *testing.T) {
	files, _ := filepath.Glob("testdata/*")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil || len(data) == 0 {
			continue
		}
		for off := 0; off < len(data); off += 900000 - 19 {
			checkDirectBWT(t, data[off:min(off+900000-19, len(data))])
		}
	}
}

func FuzzDirectBWT(f *testing.F) {
	for _, s := range []string{"", "a", "aa", "ab", "ba", "banana", "mississippi", "abababab", "\x00\xff\x00"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, s []byte) {
		if len(s) > 1<<16 {
			s = s[:1<<16]
		}
		checkDirectBWT(t, s)
	})
}
