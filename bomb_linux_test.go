// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && !race

package bzip2

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

const bombChildEnv = "BZIP2_BOMB_CHILD"

// bombAddressSpace is the child's RLIMIT_AS, the in-process equivalent of
// `ulimit -v`: far below the 1 GiB endless run and the 192 MiB x workers a
// decoder that buffered its input or its output would need, above the Go
// runtime's own reservations.
const bombAddressSpace = 3 << 30

// TestBombsUnderMemoryLimits re-runs the bomb tests in a child process started
// with GOMEMLIMIT and a ulimit -v of its own, so a regression that buffers the
// bomb fails there instead of taking the host's memory.
func TestBombsUnderMemoryLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes 192 MiB")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBombChild$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), bombChildEnv+"=1", "GOMEMLIMIT=256MiB")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child failed under GOMEMLIMIT=256MiB and RLIMIT_AS=%d MiB: %v\n%s", bombAddressSpace>>20, err, out)
	}
	if !bytes.Contains(out, []byte("--- PASS: TestBombChild")) {
		t.Fatalf("the child did not run its test:\n%s", out)
	}
}

// zeros is an endless source of zero bytes up to limit.
type zeros struct{ left int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.left == 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), z.left))
	clear(p[:n])
	z.left -= int64(n)
	return n, nil
}

func TestBombChild(t *testing.T) {
	if os.Getenv(bombChildEnv) == "" {
		t.Skip("runs as a child of TestBombsUnderMemoryLimits")
	}
	lim := syscall.Rlimit{Cur: bombAddressSpace, Max: bombAddressSpace}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &lim); err != nil {
		t.Fatal(err)
	}
	withKnobs(t, 0, 4<<20)

	// A bomb: 192 MiB of zeros in under a MiB, decoded in a bounded footprint.
	var comp bytes.Buffer
	w, err := NewWriterOptions(&comp, WithLevel(9), WithConcurrency(2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, &zeros{left: 192 << 20}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if comp.Len() > 1<<20 {
		t.Fatalf("the bomb is %d bytes", comp.Len())
	}
	r := NewReaderOptions(bytes.NewReader(comp.Bytes()), WithConcurrency(2))
	n, err := io.Copy(io.Discard, r)
	if err != nil || n != 192<<20 {
		t.Fatalf("the bomb gave %d bytes, %v", n, err)
	}
	_ = r.Close()

	// An endless run with no block magic: refused, after a bounded read-ahead.
	src := &onesFrom{limit: 1 << 30}
	r = NewReaderOptions(io.MultiReader(bytes.NewReader([]byte("BZh9")), src), WithConcurrency(3))
	_, err = io.Copy(io.Discard, r)
	var se StructuralError
	if !errors.As(err, &se) {
		t.Fatalf("the endless run gave %v, want a structural error", err)
	}
	_ = r.Close()
}
