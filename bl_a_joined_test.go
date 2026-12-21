package bzip2

import (
	"slices"
	"testing"
)

// TestBuildLengthsTakesJoinedNodesOnceTheLeavesRunOut asserts the values, and
// not merely that nothing crashes, where the leaf queue is empty and only
// joined nodes are left, and where a joined node is lighter or equal to the
// next leaf. It lives in a file that sorts first so that, were the guard
// removed, it is the test that reports it.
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
					t.Errorf("%s: crashed with %v", c.name, r)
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
