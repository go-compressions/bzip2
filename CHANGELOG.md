# Changelog

Versions follow [semver](https://semver.org); below v1, a breaking change bumps
the minor.

## v0.5.1

Documentation only: the code of the package is that of v0.5.0.

### Fixed (documentation)

- The README gave the decoder's allocation counts (0 per stream when reused)
  without saying that they are the serial decoder's, `WithConcurrency(1)`. The
  default Reader, on several cores, allocates for each input, reused or not.
- The README no longer gives "400-800" allocations for `compress/bzip2`: the
  figure named no input, and no test measured it.
- The README and the package documentation said that every archive in the tests
  is read back by two foreign decoders. It is the round-trip corpus and one
  archive of several blocks.

## v0.5.0

### Added

- `WithSingleStream()`: a `Reader` that accepts exactly one stream. Anything
  after it, another stream included, is a `StructuralError` ("data after the end
  of the stream") returned once the first stream's data has been read. For
  containers whose payload is one stream and whose other readers stop there. The
  default is unchanged: concatenated streams are read as one.
- `FuzzSingleStream`: the option gives the same answer at every concurrency, and
  accepts nothing the default reader refuses.

## v0.4.0

MINOR below v1: `NewWriter`, `NewWriterLevel` and `NewReader` are parallel by
default now, which changes their CPU and memory profile (not their output).

### Added

- `MaxConcurrency` (64): `WithConcurrency` is capped at it.
- The parallel decoder falls back to the serial one for streams of very many
  tiny blocks or concatenated tiny streams, and no longer copies its buffered
  tail at every block magic (it allocated 12 GiB for 2 MiB of one-byte streams).
- **Multi-core compression.** Blocks are compressed concurrently and written in
  order. The output is byte-identical to the serial encoder's for every
  concurrency value (a test asserts it for 1, 2, 3 and 8, at levels 1 and 9, on
  block boundaries and on the adversarial inputs).
- **Multi-core decompression.** The stream is scanned for the 48-bit block magic
  at bit granularity; candidate blocks are decoded concurrently and chained in
  order. A false magic (the same 48 bits inside a block's data) is detected when
  the chain does not close, and the decoder falls back to the serial path from
  that block on. The per-block CRCs and the combined stream CRC are still
  checked, and every error is the serial decoder's (a fuzz target and an
  equality corpus assert it).
- `WithConcurrency(n)`, `WithLevel(level)`, `NewWriterOptions`,
  `NewReaderOptions`. The default is `runtime.GOMAXPROCS(0)`; `1` is the exact
  serial path.
- `Reader.Close`, which stops the decoder's goroutines and waits for the one
  reading the source (so does `Reset`). A Reader that is dropped without
  `Close` is cleaned up by the garbage collector.
- `FuzzParallelDecode`, with its corpus.

### Changed

- `NewWriter`, `NewWriterLevel` and `NewReader` are parallel by default
  (hence the MINOR bump). Memory grows with the concurrency; see the README for
  the formula. Pass `WithConcurrency(1)` to `NewWriterOptions` /
  `NewReaderOptions` for the old footprint.
- CI no longer runs on hosted macOS: the package has no darwin-specific code
  and arm64 is covered by the `ubuntu-24.04-arm` lane. `TestAllocationsPerStream`,
  last seen flaky on macOS, is now run on a Mac by hand, and nothing enforces
  that run.

## v0.3.2

- Test and doc nits from the #12/#15 reviews: `TestAllocationsPerStream` now
  says the cause of the macOS flake is UNKNOWN (the io.Discard pool theory in
  the v0.3.1 entry is a guess, not a finding), and the fresh-Reader bound
  depends on the race detector: at most 4 without `-race`, 5 with it (measured
  on linux/amd64 through offload, both modes; CI runs `-race` and reads 5 on
  all four platforms). doc.go says 0.02%, as measured. README states the same allocation
  figures (4 fresh, 5 under `-race`, 0 reused) instead of an amd64/arm64 split.
- Erratum about v0.3.1: its "5 or 6 fresh" allocation figure and the claim that
  the 5/6 split was a platform difference were wrong. The split is the race
  detector (4 without `-race`, 5 with it), not amd64 against arm64, and the
  bound of 6 was looser than anything measured.

## v0.3.1

### Changed

- Multi-table Huffman coder: two to six tables per block, groups reassigned by
  four passes, table count from the reference's thresholds (documented in the
  README with a measurement of what moving them does).
- Code-length construction uses two queues (one sort of the leaves) instead of
  re-sorting a list at every join; output is identical, checked against the
  sorted-list version on random, Fibonacci, tied and single-symbol weights.

### Fixed

- README: one coherent set of speed figures; the decoder's allocation counts
  are the decoder's alone (0 per stream when reused, 5 or 6 fresh); a selector is
  refused at the sixth one bit at the latest.

- `TestAllocationsPerStream` failed once on main CI (macOS arm64: 1 allocation
  with a reused Reader, want 0) although the same commit passed on the PR and
  everywhere else. AllocsPerRun counts every malloc of the process, so the
  measurement is now pinned: private sink and buffer instead of io.Discard's
  pooled ReadFrom, collector off with a full collection before each attempt, and
  the minimum of five attempts (a decoder allocation is on every run, a foreign
  one is not). The bound is unchanged (0 reused, at most 6 fresh). The source of
  the stray allocation was not reproduced (300 runs at GOGC=1 on linux/amd64 all
  read 0), so this is a hardening, not a proven root cause.
- doc.go, the `tableThresholds` comment and the README now agree on the figures
  (+0.02% binary, +0.93% tar) and on the thresholds finding; the README says
  where the pre-multi-table sizes were measured.

### Known defect

- Speed against `bzip2 -9` 1.0.8 on a Go binary: 1410 ms against 1225 ms
  (0.87 of its speed, single core, AMD EPYC 7702). The multi-table stage costs
  the time; fewer passes cost bytes. Open. Sizes are within +0.02% (binary) and
  +0.93% (tar) of the reference.
- Small streams: higher table-count thresholds would shrink them by 5-24%.
  Follow-up, not done in this change: choose the table count per block, or
  raise the thresholds (measurement in the README).

## v0.3.0 - 2026-12-21

### Added

- A decoder 1.6 to 1.9 times faster than `compress/bzip2` (#11).

## v0.2.1 - 2026-12-20

Faster compression, same API (#10). Tagged and released on the same day: the
tagged commit is dated 2026-12-20 00:32 UTC and the release was published
minutes later, at 00:35 UTC.

### Changed

- The block sort is linear-time (SA-IS on the block's least rotation, adapted
  from Go's `index/suffixarray`; see `LICENSE.go-sais`), replacing the
  prefix-doubling sort. On a Go binary it is still slightly slower than
  `bzip2 -9` (0.975 of its speed); it is faster on the other inputs measured.
- The sort buffers are reused from block to block, so total bytes allocated
  while compressing fall from 545 to 61 MiB on a Go binary and from 391 to
  39 MiB on a text tar. They stay allocated as long as the `Writer` is reachable.

### Output

- The format is unchanged, and the output is byte-identical to v0.2.0 on the
  inputs measured. On some periodic blocks the 24-bit origin pointer can name
  another, equal rotation: the compressed bytes then differ from v0.2.0, with the
  same length and the same decoded data. This matters only when compressed
  files are compared or hashed across versions.
- The size gap to `bzip2 -9` is unchanged (+2.8% on the Go binary, +5.6% on the
  tar): the writer still uses a single Huffman code per block.

### Other

- Fuzz: a nightly workflow that fuzzes every target (#8).
- Audit for memory bombs: none found, and tests pin why (#6).
- Go toolchain bumps (#4, #5, #7).

## v0.2.0 - 2026-12-20

The tag was created on 2026-10-04; the release was published afterwards, on the
date shown.

- CI pins Go 1.27.1 instead of `stable` (#3).

## v0.1.1 - 2026-12-20

The tag was created on 2026-09-26; the release was published afterwards, on the
date shown.

- README: the organisation's banner for this repository (#2).

## v0.1.0 - 2026-12-20

Initial release: the first tag of the repository, created on 2026-09-25. The
release was published afterwards, on the date shown, and its notes say nothing
more.
