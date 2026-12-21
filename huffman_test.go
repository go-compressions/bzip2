// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// sortedListLengths is the construction buildLengths replaced: sort the live
// list again at every join. It is the oracle for the two-queue one.
func sortedListLengths(weight []int64) (lengths []uint8, ok bool) {
	nodes := make([]node, 0, 2*len(weight))
	live := make([]int32, 0, len(weight))
	for i := range weight {
		nodes = append(nodes, node{weight: weight[i], left: -1, right: -1})
		live = append(live, int32(i))
	}
	for len(live) > 1 {
		slices.SortFunc(live, func(a, b int32) int {
			if nodes[a].weight != nodes[b].weight {
				if nodes[a].weight < nodes[b].weight {
					return -1
				}
				return 1
			}
			return int(a - b)
		})
		a, b := live[0], live[1]
		nodes = append(nodes, node{weight: nodes[a].weight + nodes[b].weight, left: a, right: b})
		live = append(live[2:], int32(len(nodes)-1))
	}
	lengths = make([]uint8, len(weight))
	ok = true
	var walk func(i int32, depth int)
	walk = func(i int32, depth int) {
		nd := nodes[i]
		if nd.left < 0 {
			if depth == 0 {
				depth = 1
			}
			if depth > maxCodeLen {
				ok = false
				depth = maxCodeLen
			}
			lengths[i] = uint8(depth)
			return
		}
		walk(nd.left, depth+1)
		walk(nd.right, depth+1)
	}
	walk(int32(len(nodes)-1), 0)
	return lengths, ok
}

// TestTwoQueueBuildMatchesTheSortedList: the same lengths, and the same verdict
// on the depth limit, as sorting at every join, on skewed, flat, tied, tiny and
// Fibonacci-like weights.
func TestTwoQueueBuildMatchesTheSortedList(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	check := func(w []int64) {
		t.Helper()
		want, wantOK := sortedListLengths(w)
		got := make([]uint8, len(w))
		gotOK := buildLengths(w, got)
		if gotOK != wantOK || !slices.Equal(got, want) {
			t.Fatalf("weights %v: got %v %v, want %v %v", w, got, gotOK, want, wantOK)
		}
	}
	for range 3000 {
		n := 1 + rng.IntN(258)
		w := make([]int64, n)
		for i := range w {
			switch rng.IntN(4) {
			case 0:
				w[i] = 1 // many ties
			case 1:
				w[i] = int64(rng.IntN(4))<<8 + 1
			case 2:
				w[i] = int64(rng.IntN(1<<20))<<8 + 1
			default:
				w[i] = int64(1) << uint(rng.IntN(40))
			}
		}
		check(w)
	}
	fib := []int64{1, 1}
	for len(fib) < 40 {
		fib = append(fib, fib[len(fib)-1]+fib[len(fib)-2])
	}
	check(fib)
	check([]int64{5})
	check([]int64{3, 3})
}

// TestBuildLengthsTakesJoinedNodesOnceTheLeavesRunOut asserts the values, and
// not merely that nothing crashes, where the leaf queue is empty and only
// joined nodes are left, and where a joined node is lighter or equal to the
// next leaf.
func TestBuildLengthsTakesJoinedNodesOnceTheLeavesRunOut(t *testing.T) {
	cases := []struct {
		name   string
		weight []int64
		want   []uint8
	}{
		{"four equal", []int64{1, 1, 1, 1}, []uint8{2, 2, 2, 2}},
		{"joined lighter than the next leaf", []int64{1, 1, 100}, []uint8{2, 2, 1}},
		{"joined equal to the next leaf goes after it", []int64{1, 1, 2}, []uint8{2, 2, 1}},
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: panicked: %v", c.name, r)
				}
			}()
			got := make([]uint8, len(c.weight))
			if !buildLengths(c.weight, got) {
				t.Errorf("%s: reported a length over the limit", c.name)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%s: lengths %v, want %v", c.name, got, c.want)
			}
		}()
	}
}
