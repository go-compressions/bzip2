// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"testing"
	"time"
)

// benchInputs are the three real-world shapes plus the worst cases of a block
// sort. They are generated, not shipped: the binary is the Go toolchain's own
// `go` command (a ~15 MB statically linked executable, like the firmware images
// this package compresses), the text is a tar of the standard library's sources,
// and the random block is a fixed PCG stream.
func benchInputs(tb testing.TB) (names []string, data map[string][]byte) {
	tb.Helper()
	data = map[string][]byte{}
	if exe, err := os.ReadFile(filepath.Join(runtime.GOROOT(), "bin", "go")); err == nil {
		data["binary"] = exe
	} else if exe, err := os.ReadFile(os.Args[0]); err == nil {
		data["binary"] = exe
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	_ = filepath.WalkDir(filepath.Join(runtime.GOROOT(), "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".go" || tarBuf.Len() > 32<<20 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		_ = tw.WriteHeader(&tar.Header{Name: p, Size: int64(len(b)), Mode: 0o644})
		_, _ = tw.Write(b)
		return nil
	})
	_ = tw.Close()
	data["text-tar"] = tarBuf.Bytes()
	r := rand.New(rand.NewPCG(7, 8))
	rnd := make([]byte, 8<<20)
	for i := range rnd {
		rnd[i] = byte(r.Uint32())
	}
	data["random"] = rnd
	const n = 8 << 20
	for name, s := range worstCases(n) {
		data["worst-"+name] = s
	}
	for name := range data {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, data
}

func compressOurs(b []byte) int {
	var out countWriter
	w, _ := NewWriterOptions(&out, WithLevel(9), WithConcurrency(1)) // single core
	_, _ = w.Write(b)
	_ = w.Close()
	return int(out)
}

type countWriter int

func (c *countWriter) Write(p []byte) (int, error) { *c += countWriter(len(p)); return len(p), nil }

func compressRef(b []byte) (int, error) {
	cmd := exec.Command("bzip2", "-9", "-c")
	cmd.Stdin = bytes.NewReader(b)
	var out countWriter
	cmd.Stdout = &out
	err := cmd.Run()
	return int(out), err
}

// BenchmarkVsReference times this package against bzip2(1) -9 on the same bytes,
// in interleaved rounds (ours, reference, ours, reference, ...), and reports the
// medians. Run with -benchtime=1x on a pinned core; BZIP2_ROUNDS sets the rounds.
//
// The reference includes process start-up and the pipe, which is a few ms against
// seconds of work. Skipped when no bzip2 is installed.
func BenchmarkVsReference(b *testing.B) {
	if _, err := exec.LookPath("bzip2"); err != nil {
		b.Skip("no bzip2 on PATH")
	}
	out, _ := exec.Command("bzip2", "--version").CombinedOutput()
	b.Logf("reference: %.60s", out)
	names, data := benchInputs(b)
	rounds := 5
	if v := os.Getenv("BZIP2_ROUNDS"); v != "" {
		rounds = 0
		for _, c := range v {
			rounds = rounds*10 + int(c-'0')
		}
	}
	b.ResetTimer()
	for range b.N {
		for _, name := range names {
			in := data[name]
			var ours, ref []time.Duration
			var oursSize, refSize int
			for range rounds {
				t := time.Now()
				oursSize = compressOurs(in)
				ours = append(ours, time.Since(t))
				t = time.Now()
				var err error
				refSize, err = compressRef(in)
				ref = append(ref, time.Since(t))
				if err != nil {
					b.Fatal(err)
				}
			}
			slices.Sort(ours)
			slices.Sort(ref)
			mo, mr := ours[len(ours)/2], ref[len(ref)/2]
			b.Logf("%-18s in %9d  ours %8.1f ms %9d B   ref %8.1f ms %9d B   ratio ref/ours %.2f  size ours/ref %.4f",
				name, len(in), float64(mo)/1e6, oursSize, float64(mr)/1e6, refSize,
				float64(mr)/float64(mo), float64(oursSize)/float64(refSize))
		}
	}
}

// TestRoundTripWithTool: what this package writes, bzip2(1) reads back, on the
// real-world shapes and every worst case, at levels 1 and 9 (several blocks).
func TestRoundTripWithTool(t *testing.T) {
	if _, err := exec.LookPath("bzip2"); err != nil {
		t.Skip("no bzip2 on PATH")
	}
	if testing.Short() {
		t.Skip("short")
	}
	names, data := benchInputs(t)
	for _, name := range names {
		in := data[name]
		if len(in) > 4<<20 {
			in = in[:4<<20]
		}
		for _, level := range []int{1, 9} {
			var comp bytes.Buffer
			w, _ := NewWriterLevel(&comp, level)
			_, _ = w.Write(in)
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bzip2", "-dc")
			cmd.Stdin = &comp
			got, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s level %d: bzip2 -d: %v", name, level, err)
			}
			if sha256.Sum256(got) != sha256.Sum256(in) {
				t.Fatalf("%s level %d: tool read back different bytes", name, level)
			}
		}
	}
}

var _ io.Writer = (*countWriter)(nil)
