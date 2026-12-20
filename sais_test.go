// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"math/rand"
	"slices"
	"testing"
)

// naiveSuffixArray sorts the suffixes of s the slow way; a shorter suffix that
// is a prefix of a longer one comes first, as with an imaginary smallest
// sentinel.
func naiveSuffixArray(s []int32) []int32 {
	sa := make([]int32, len(s))
	for i := range sa {
		sa[i] = int32(i)
	}
	slices.SortFunc(sa, func(a, b int32) int { return slices.Compare(s[a:], s[b:]) })
	return sa
}

// checkSais runs both entry points, with both tmp sizes, on one text.
func checkSais(t *testing.T, s []int32, max int) {
	t.Helper()
	want := naiveSuffixArray(s)
	for _, tmpLen := range []int{max, 2 * max} {
		sa := make([]int32, len(s))
		sais_32(s, max, sa, make([]int32, tmpLen))
		if !slices.Equal(sa, want) {
			t.Fatalf("sais_32 (tmp %d) of %v = %v, want %v", tmpLen, s, sa, want)
		}
	}
	if max > 256 {
		return
	}
	b := make([]byte, len(s))
	for i, v := range s {
		b[i] = byte(v)
	}
	for _, tmpLen := range []int{256, 512} {
		sa := make([]int32, len(b))
		sais_8_32(b, 256, sa, make([]int32, tmpLen))
		if !slices.Equal(sa, want) {
			t.Fatalf("sais_8_32 (tmp %d) of %v = %v, want %v", tmpLen, b, sa, want)
		}
	}
}

// TestSaisAgainstNaive covers every text over a 3-letter alphabet up to length
// 9, then structured and random longer ones, so that each branch of both SA-IS
// entry points (few or many LMS substrings, repeated or unique ones, recursion)
// is taken.
func TestSaisAgainstNaive(t *testing.T) {
	for n := 0; n <= 9; n++ {
		s := make([]int32, n)
		for {
			checkSais(t, s, 3)
			i := 0
			for i < n && s[i] == 2 {
				s[i] = 0
				i++
			}
			if i == n {
				break
			}
			s[i]++
		}
	}
	rng := rand.New(rand.NewSource(1))
	for _, alpha := range []int{2, 3, 5, 40, 256} {
		for _, n := range []int{10, 50, 300, 2000} {
			s := make([]int32, n)
			for i := range s {
				s[i] = int32(rng.Intn(alpha))
			}
			checkSais(t, s, alpha)
			// A repeated word forces equal LMS substrings and recursion.
			w := s[:min(n, 7)]
			checkSais(t, slices.Repeat(w, 1+n/len(w)), alpha)
		}
	}
	// A text over a large alphabet exercises the int32 entry point only.
	big := make([]int32, 500)
	for i := range big {
		big[i] = int32(rng.Intn(1000))
	}
	checkSais(t, big, 1000)
}

func TestSaisRefusesMisuse(t *testing.T) {
	for name, f := range map[string]func(){
		"8_32 sa length":  func() { sais_8_32(make([]byte, 3), 256, make([]int32, 2), make([]int32, 256)) },
		"8_32 tmp length": func() { sais_8_32(make([]byte, 3), 256, make([]int32, 3), make([]int32, 255)) },
		"32 sa length":    func() { sais_32(make([]int32, 3), 4, make([]int32, 2), make([]int32, 4)) },
		"32 tmp length":   func() { sais_32(make([]int32, 3), 4, make([]int32, 3), make([]int32, 3)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}
