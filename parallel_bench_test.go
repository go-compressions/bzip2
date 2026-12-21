// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"
)

// runTool pipes in through a command and returns what it wrote.
func runTool(in []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdin = bytes.NewReader(in)
	return cmd.Output()
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func median(d []time.Duration) time.Duration {
	slices.Sort(d)
	return d[len(d)/2]
}

// BenchmarkParallelFootprint reports B/op of a whole compression and of a whole
// decompression of 24 MB of text at each concurrency: what the README's memory
// formula is checked against (little of it is garbage, the buffers are reused).
func BenchmarkParallelFootprint(b *testing.B) {
	_, data := benchInputs(b)
	in := data["text-tar"]
	b.Logf("GOMAXPROCS %d, text-tar %d bytes", runtime.GOMAXPROCS(0), len(in))
	for len(in) < 24<<20 {
		in = append(in, in...)
	}
	in = in[:24<<20]
	for _, n := range []int{1, 2, 4, 8} {
		var comp bytes.Buffer
		w, _ := NewWriterOptions(&comp, WithLevel(9), WithConcurrency(n))
		_, _ = w.Write(in)
		_ = w.Close()
		b.Run("compress/"+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				w, _ := NewWriterOptions(io.Discard, WithLevel(9), WithConcurrency(n))
				_, _ = w.Write(in)
				_ = w.Close()
			}
		})
		b.Run("decompress/"+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				r := NewReaderOptions(bytes.NewReader(comp.Bytes()), WithConcurrency(n))
				_, _ = io.Copy(io.Discard, r)
				_ = r.Close()
			}
		})
	}
}

// BenchmarkParallelVsTools is measureVsTools on one core (offload bench pins a
// benchmark to one core; for more, run TestMeasureVsTools through offload test).
func BenchmarkParallelVsTools(b *testing.B) {
	for range b.N {
		measureVsTools(b)
	}
}

// TestMeasureVsTools is the multi-core measurement: it does nothing unless
// BZIP2_MEASURE=1. Run it with `offload test --cores N -run MeasureVsTools -v`
// and BZIP2_THREADS=N.
func TestMeasureVsTools(t *testing.T) {
	if os.Getenv("BZIP2_MEASURE") != "1" {
		t.Skip("set BZIP2_MEASURE=1")
	}
	measureVsTools(t)
}

// toolBin resolves a tool in BZIP2_TOOLS_DIR first (a directory of unpacked
// packages on a host where nothing may be installed), then on PATH.
func toolBin(name string) (string, bool) {
	if d := os.Getenv("BZIP2_TOOLS_DIR"); d != "" {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	p, err := exec.LookPath(name)
	return p, err == nil
}

// measureVsTools times this package at BZIP2_THREADS threads against
// bzip2(1) (one thread), lbzip2 -n N and pbzip2 -pN, for compression and for
// decompression of the same bytes, in interleaved rounds (BZIP2_ROUNDS, default
// 3), and logs the medians. Tools that are not installed are skipped.
func measureVsTools(b testing.TB) {
	n := envInt("BZIP2_THREADS", 1)
	rounds := envInt("BZIP2_ROUNDS", 3)
	nArg := strconv.Itoa(n)
	type tool struct {
		name       string
		comp, decp []string
	}
	var tools []tool
	for _, t := range []tool{
		{"bzip2", []string{"-9", "-c"}, []string{"-dc"}},
		{"lbzip2", []string{"-9", "-c", "-n", nArg}, []string{"-dc", "-n", nArg}},
		{"pbzip2", []string{"-9", "-c", "-p" + nArg}, []string{"-dc", "-p" + nArg}},
	} {
		if p, ok := toolBin(t.name); ok {
			t.name = p
			tools = append(tools, t)
		}
	}
	names, data := benchInputs(b)
	for range 1 {
		for _, name := range names {
			in := data[name]
			ref, err := runTool(in, "bzip2", "-9", "-c")
			if err != nil {
				b.Fatal(err)
			}
			ours := map[string][]time.Duration{}
			var oursSize int
			for range rounds {
				t0 := time.Now()
				var out countWriter
				w, _ := NewWriterOptions(&out, WithLevel(9), WithConcurrency(n))
				_, _ = w.Write(in)
				_ = w.Close()
				ours["c"] = append(ours["c"], time.Since(t0))
				oursSize = int(out)

				t0 = time.Now()
				r := NewReaderOptions(bytes.NewReader(ref), WithConcurrency(n))
				got, err := io.Copy(io.Discard, r)
				if err != nil || got != int64(len(in)) {
					b.Fatal(got, err)
				}
				_ = r.Close()
				ours["d"] = append(ours["d"], time.Since(t0))

				for _, t := range tools {
					t0 = time.Now()
					if _, err := runTool(in, t.name, t.comp...); err != nil {
						b.Fatal(t.name, err)
					}
					ours[t.name+"/c"] = append(ours[t.name+"/c"], time.Since(t0))
					t0 = time.Now()
					if _, err := runTool(ref, t.name, t.decp...); err != nil {
						b.Fatal(t.name, err)
					}
					ours[t.name+"/d"] = append(ours[t.name+"/d"], time.Since(t0))
				}
			}
			ms := func(k string) float64 { return float64(median(ours[k])) / 1e6 }
			line := "threads " + nArg + " " + name + " in " + strconv.Itoa(len(in)) +
				" size ours/ref " + strconv.FormatFloat(float64(oursSize)/float64(len(ref)), 'f', 4, 64) +
				"  compress ms: ours " + strconv.FormatFloat(ms("c"), 'f', 1, 64)
			for _, t := range tools {
				line += " " + filepath.Base(t.name) + " " + strconv.FormatFloat(ms(t.name+"/c"), 'f', 1, 64)
			}
			line += "  decompress ms: ours " + strconv.FormatFloat(ms("d"), 'f', 1, 64)
			for _, t := range tools {
				line += " " + filepath.Base(t.name) + " " + strconv.FormatFloat(ms(t.name+"/d"), 'f', 1, 64)
			}
			b.Log(line)
		}
	}
}
