// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	"io"
	"os/exec"
	"testing"
)

// BenchmarkDecode times the standard library's decoder against this package's
// on the same compressed bytes (made by bzip2 -9 when it is installed, else by
// this package). Run it with -count and compare the "std" and "ours" rows; they
// alternate within each count, so a drift in the machine hits both.
func BenchmarkDecode(b *testing.B) {
	names, data := benchInputs(b)
	for _, name := range names {
		raw := data[name]
		var stream []byte
		if _, err := exec.LookPath("bzip2"); err == nil {
			cmd := exec.Command("bzip2", "-9", "-c")
			cmd.Stdin = bytes.NewReader(raw)
			stream, _ = cmd.Output()
		}
		if len(stream) == 0 {
			var buf bytes.Buffer
			z, _ := NewWriterLevel(&buf, 9)
			_, _ = z.Write(raw)
			_ = z.Close()
			stream = buf.Bytes()
		}
		b.Run(name+"/std", func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			for range b.N {
				n, err := io.Copy(io.Discard, stdbzip2.NewReader(bytes.NewReader(stream)))
				if err != nil || n != int64(len(raw)) {
					b.Fatal(n, err)
				}
			}
		})
		b.Run(name+"/ours", func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			z := NewReaderOptions(nil, WithConcurrency(1)) // single core
			for range b.N {
				z.Reset(bytes.NewReader(stream))
				n, err := io.Copy(io.Discard, z)
				if err != nil || n != int64(len(raw)) {
					b.Fatal(n, err)
				}
			}
		})
	}
}
