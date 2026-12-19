// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"testing"
	"time"
)

// BenchmarkStages times each stage of the writer over the real-world inputs, cut
// into 900 KB blocks: where the time goes, which is what decides what to speed up
// next. Run with -benchtime=1x.
func BenchmarkStages(b *testing.B) {
	names, data := benchInputs(b)
	for range b.N {
		for _, name := range names {
			if name != "binary" && name != "text-tar" && name != "random" {
				continue
			}
			in := data[name]
			var sorter blockSorter
			var tSort, tMTF, tHuff, tBits time.Duration
			for off := 0; off < len(in); off += 900000 - 19 {
				blk := in[off:min(off+900000-19, len(in))]
				t := time.Now()
				bwt, _ := sorter.transform(blk)
				tSort += time.Since(t)
				t = time.Now()
				syms, used := moveToFront(bwt)
				tMTF += time.Since(t)
				t = time.Now()
				alpha := len(used) + 2
				freq := make([]int32, alpha)
				for _, s := range syms {
					freq[s]++
				}
				lengths := codeLengths(freq, alpha)
				codes := assignCodes(lengths)
				tHuff += time.Since(t)
				t = time.Now()
				var cw countWriter
				bw := newBitWriter(&cw)
				for _, s := range syms {
					bw.writeBits(uint(lengths[s]), uint64(codes[s]))
				}
				tBits += time.Since(t)
			}
			b.Logf("%-10s sort %7.1f ms  mtf %7.1f ms  huffman %7.1f ms  emit %7.1f ms",
				name, float64(tSort)/1e6, float64(tMTF)/1e6, float64(tHuff)/1e6, float64(tBits)/1e6)
		}
	}
}
