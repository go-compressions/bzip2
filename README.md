<p align="center"><img src="https://raw.githubusercontent.com/go-compressions/brand/main/social/go-compressions-bzip2.png" alt="go-compressions/bzip2" width="720"></p>

# bzip2

The **encoder** Go's standard library does not have, and a **decoder** about
1.6-1.9 times faster than its own — pure Go, `CGO_ENABLED=0`, builds for every
target Go builds for.

```go
z := bzip2.NewWriter(f)
io.Copy(z, src)
z.Close()          // the stream is complete only after this returns
```

`compress/bzip2` decompresses and nothing more, so a Go program that can *read* a
`.tar.bz2` cannot *write* one, and the usual answer is to shell out to the bzip2
binary: a C program, an external dependency, and absent on most cross-compilation
targets.

```go
r := bzip2.NewReader(f)    // concatenated streams are read as one
io.Copy(dst, r)            // both checksums are verified
```

## The decoder

It exists because it is faster, and for no other reason. On one core of the
build host (an AMD Ryzen 9 7950X, Go 1.27.5, `bzip2 -9` input, medians of
interleaved rounds, a fresh standard-library reader against a reused one of
ours):

| input | `compress/bzip2` | this | ratio |
|---|---|---|---|
| Go binary, 17.3 MB | 544 ms | 283 ms | 1.92 |
| text tar | 563 ms | 355 ms | 1.58 |

and on one core (`WithConcurrency(1)`, or `GOMAXPROCS=1`) the decoder allocates
0 times per stream when the Reader is reused through `Reset` (4 for a fresh
`NewReader`, which allocates its buffers, or 5 under `-race`), as measured by
`TestAllocationsPerStream` with the source reader reset rather than counted;
`compress/bzip2` has no `Reset`, so it allocates its buffers again for every
stream. On several cores, which is the default, a reused Reader allocates for
each input: a 256 KiB buffer to see whether the input ends inside it, and, when
it does not, the goroutines that decode its blocks and their buffers. The Huffman
tables are a
10-bit lookup table with a tree behind it for longer codes, the bits are refilled
64 at a time, and the block CRC is slicing-by-8. It refuses what the standard
library refuses (`StructuralError`, same texts, but a type of this package: code
that matches the standard library's `bzip2.StructuralError` with `errors.As`
must match this one), checks the block and stream CRCs, takes its memory from
the declared level (`level * 400 KB`) and reads concatenated streams. A zero
`Reader` works once it has been `Reset`.

Differences, all of them:

- **After a run-length count byte it forgets the previous byte**, as the format's
  reference does, where `compress/bzip2` lets `AAAA` `0` `AAAA` continue a run:
  such a stream decodes to different bytes.
- **`WithSingleStream()` has no counterpart there.** `NewReaderOptions(r,
  WithSingleStream())` reads exactly one stream: whatever follows it, another
  stream included, is a `StructuralError` ("data after the end of the stream")
  returned after the first stream's bytes. It is for a format that holds one
  stream and whose other readers would stop there, so that data they never see
  is refused instead of being appended.
- **Against the `bzip2` program**, this decoder and `compress/bzip2` agree with
  each other and both differ from it twice: bytes after the last stream are an
  error here, where `bzip2 -dc` ignores them and exits 0; and a Huffman code
  that is incomplete is decoded here, where `bzip2` refuses it.

A fuzz target decodes arbitrary bytes with this package and with
`compress/bzip2`. It compares the bytes when both succeed and nothing else when
both fail (neither the bytes delivered before the error nor its text); when only
one fails, or the bytes differ, a second decoder in the tests, plain and sharing
nothing with the package, reads the stream, and the target fails unless this
package gave the same bytes. The verdict is therefore the same on every machine;
where the `bzip2` program is installed, and reads the stream, its bytes must be
the same too.

## Untrusted input

The encoder's question is what its input can make it hold or spend; the
decoder's is what a header can make it allocate.

- **Memory is fixed by the level and the concurrency**, not by the input: per
  block in flight, one block buffer of
  `level * 100 KiB`, allocated once and never grown (the run-length pass can turn
  runs of four into five bytes, which is what the 19-byte slack is for; a test
  asserts `cap` never moves, on random data, zeros, periods of 2 and 3, two equal
  halves and runs of exactly four). The level is checked before it sizes anything.
- **Time is O(n) per block** whatever the bytes. The block is rotated to its
  least rotation (a Lyndon-word argument: for a power of a Lyndon word, suffix
  order equals rotation order), and its suffixes are sorted with SA-IS (Nong,
  Zhang and Chan), taken from Go's `index/suffixarray` (BSD, see
  `LICENSE.go-sais`). There is no fallback sorter and no input that is slow:
  8 MiB of one byte, of period 2 or of a Fibonacci word, take 38-332 ms where
  the reference `bzip2 -9` takes 100-2142 ms (the table below). The old prefix-doubling sort
  is kept in the tests as the oracle, and a fuzz target compares the two.
- The sorter's arrays (about 9 bytes per block byte at most) belong to the
  `Writer` and are reused by every block.
- **The decoder reads no more than it needs to refuse.** A selector is an index in
  unary and is refused at the sixth one bit at the latest (there are at most six trees), so an endless run of ones costs
  one buffer, not the input (a test feeds it 64 MiB of `0xFF` and asserts that
  at most two buffers were read). The other loops driven by the input are
  bounded by a counter or by the length of the input: run lengths are refused
  past 2 Mi, and a code length that walks up and down forever is stopped by the
  end of the input, in time linear in it.
- `FuzzRoundTrip` (arbitrary bytes, split and level) is read back by the standard
  library's decoder, which checks both checksums.
- `FuzzSingleStream` holds `WithSingleStream` to the default reader: the same
  answer at every concurrency, never a byte the default reader would not have
  given, and nothing accepted that it refuses.

## Multi-core

Both directions use several cores. `NewWriterOptions(w, WithLevel(9),
WithConcurrency(n))` and `NewReaderOptions(r, WithConcurrency(n))` take the
number of blocks worked on at once. The default is `runtime.GOMAXPROCS(0)`;
`n < 1` means the default, and **`WithConcurrency(1)` is the exact serial path**
(the code that ran before this option existed). `NewWriter`, `NewWriterLevel` and `NewReader` keep
their signatures and now use the default. A parallel `Reader` owns goroutines:
call `Close` (or drop it; a cleanup stops the goroutines).

- **Compression is byte-identical** to the serial encoder for every
  concurrency: blocks are cut at the same places, encoded independently, and
  their bit strings are joined in order (blocks are not byte-aligned, so the
  joiner shifts them) under one combined CRC. A test compares the output for
  concurrency 1, 2, 3 and 8, levels 1 and 9, block boundaries and adversarial
  inputs.
- **Decompression** scans the input for the 48-bit block magic
  `0x314159265359` at every bit offset, decodes the segments between two magics
  in parallel and delivers them in order. A magic can also occur inside a
  block's data; such a segment fails to decode in isolation, and the reader then
  falls back to the serial decoder from the start of that block, so the result
  (bytes, errors) is the serial one. Per-block CRCs and the combined stream CRC
  are checked as before. Fuzzed by `FuzzParallelDecode` (seeds committed).
- **Memory** is `N` times a block, not a function of the input. Measured
  (24 MB of text, level 9, `B/op`):

  | concurrency | compress | decompress |
  |---|---|---|
  | 1 | 15.7 MB | 3.7 MB |
  | 2 | 26.0 MB | 30.3 MB |
  | 4 | 43.5 MB | 41.8 MB |
  | 8 | 78.2 MB | 64.7 MB |

  Encoder: about `(N + 1)` blocks, each a `level * 100 KiB` buffer plus the
  sorter (about 9 bytes per block byte), the symbol buffer and the output,
  roughly 9-10 MB per extra context at level 9. Decoder: about `N + 2`
  contexts of about 6 MiB, plus the queued segments (at most `2N + 2`, each
  capped by a fixed segment limit, so a stream with no magic is refused after a
  bounded read-ahead instead of being buffered). `TestBombsUnderMemoryLimits`
  (Linux) re-runs a 192 MiB decompression bomb and an endless run without
  magics in a child process with `GOMEMLIMIT=256MiB` and an address-space limit
  (`RLIMIT_AS`, the in-process `ulimit -v`): the bomb must stream through, the
  endless run must be refused with a `StructuralError`.
- **Concurrency is capped** at `MaxConcurrency` (64): a larger `WithConcurrency`
  is lowered to it, so a caller cannot ask for an unbounded number of contexts.
  Streams made of very many tiny blocks or streams (a mean segment under 8 KiB
  after 64 segments) fall back to the serial decoder, which is faster there than
  the hand-offs; concatenated tiny streams cost what the serial path costs.
  `Close` and `Reset` wait for the goroutine that reads the source, so it never
  outlives them (they block while the source's `Read` blocks).

### Speed

Host: a private AMD Ryzen 9 7950X (shared; Go 1.27.5, linux/amd64; the figures
are not reproducible on other hardware, rerun `go test -bench` and the tools
named below there), pinned physical cores,
median of 3 interleaved rounds, 1-minute load below 8. `lbzip2` 2.5,
`pbzip2` 1.1.13, the distribution's `bzip2`. Times in ms; ours / `bzip2 -9` / `lbzip2` /
`pbzip2`, with `-n N` / `-pN` for N threads.

Single core (ours at `WithConcurrency(1)`), compress then decompress:

| input | compress | decompress |
|---|---|---|
| binary 17.3 MB | 790 / 741 / 641 / 766 | 274 / 481 / 280 / 460 |
| random 8 MiB | 527 / 549 / 525 / 581 | 205 / 362 / 253 / 363 |
| text-tar 33.6 MB | 1156 / 1929 / 950 / 2063 | 347 / 506 / 359 / 509 |
| worst-fibonacci | 187 / 1315 / 334 / 1314 | 120 / 127 / 125 / 127 |
| worst-period2 | 144 / 886 / 85 / 910 | 22 / 36 / 32 / 39 |

N cores, compress then decompress (the host had 6 idle physical cores for the
last row; it is not the whole machine):

| input | N | compress | decompress |
|---|---|---|---|
| binary | 2 | 461 / 744 / 324 / 401 | 149 / 453 / 152 / 441 |
| binary | 4 | 271 / 763 / 175 / 241 | 85 / 455 / 96 / 443 |
| binary | 6 | 185 / 743 / 135 / 171 | 57 / 448 / 75 / 439 |
| text-tar | 2 | 652 / 1925 / 491 / 1040 | 181 / 490 / 182 / 493 |
| text-tar | 4 | 376 / 1954 / 287 / 536 | 107 / 498 / 133 / 470 |
| text-tar | 6 | 269 / 1944 / 199 / 421 | 73 / 492 / 89 / 472 |
| random | 4 | 204 / 560 / 241 / 204 | 75 / 356 / 94 / 352 |
| worst-fibonacci | 4 | 76 / 1298 / 116 / 425 | 120 / 129 / 48 / 125 |

Where we win: single-core decompression (1.2-1.8x faster than `bzip2` and
`pbzip2`, ahead of `lbzip2` on random data); multi-core decompression is
4.4-5.2x faster than `pbzip2` at 4 cores and 6.5-7.7x at 6 cores in the table
above (for example binary 439/57 at N=6), because `pbzip2` does not scale on a
single-stream file, and ahead of `lbzip2` on the large inputs; compression is on par with or ahead of
`pbzip2`.

Where we lose, honestly: `lbzip2` compresses faster than we do at every thread
count on binary and text (about 1.3x at N=4 and 1.35x at N=6 on text; 1.2x
single core), and on many-block inputs of repetitive data it is faster in both
directions. The compression columns of these tables were measured before the
multi-table Huffman coder (see the section on it below): that coder shrinks the
output to within +0.02% (binary) and +0.93% (tar) of `bzip2 -9` and costs
compression time (0.87 of `bzip2 -9`'s speed on a Go binary, single core, per the
CHANGELOG), so the compression figures here are to be re-measured. A stream with few blocks cannot use more cores than it has
blocks, and `worst-fibonacci` decompression does not scale (one dominant block).

## Levels are a block size

`NewWriterLevel(w, 1..9)` sets the block size, 100 KiB to 900 KiB — not an effort
setting. bzip2 does the same work either way; a bigger block just gives the
transform more to find redundancy in.

## How good is it

Within about 1% of the reference on large inputs, against bzip2 1.0.8 -9
(`BenchmarkVsReference`): +0.02% on a 17.3 MB Go binary (6 423 718 bytes against
6 422 514), +0.93% on 33.6 MB of Go source in a tar (4 269 278 against
4 230 132), -0.05% on random bytes. Before the multi-table coder (v0.3.0, one
table per block) the gap was +2.8% on the binary, +5.6% on the tar and +2.7% on
100 KiB of text. Those three sizes were measured on the build host (Ryzen), not
re-run on the EPYC host of the speed table below, and no v0.3.0 speed was
measured on the EPYC either; sizes do not depend on the host, speeds do, so no
before/after speed is claimed.

Speed, single core, against `bzip2 -9` 1.0.8, one set of figures: faster on the
tar, on random bytes and on repetitive input, **slower on a Go binary**, which
is an open defect (0.87 of the reference's speed). Measured on one exclusive
core of an AMD EPYC 7702 host, Go 1.27.5, the reference and this package
interleaved per input, 1-minute load under 1. Times in ms, one input at a time:

| input | this | `bzip2 -9` | reference/this |
|---|---|---|---|
| Go binary, 17.3 MB | 1410 | 1225 | 0.87 |
| text tar, 33.6 MB | 2072 | 3108 | 1.50 |
| random, 8 MiB | 895 | 982 | 1.10 |
| equal bytes, 8 MiB | 71.5 | 159.5 | 2.23 |
| period 2, 8 MiB | 264 | 1605 | 6.07 |
| Fibonacci, 8 MiB | 332 | 2142 | 6.45 |

The worst case is linear: no input is slow. The gap on the Go binary is the
price of the multi-table stage (four reassignment passes over the groups);
one pass costs less time and more bytes (on another host, 851 ms and
6 520 761 bytes against 936 ms and 6 456 597 with four), so fewer passes are not
a better trade, and the defect stays open.

Each block uses two to six Huffman tables, more of them for longer blocks. The
groups of fifty symbols start spread over the tables in order, and four passes
then move every group to the table that codes it in the fewest bits and rebuild
the tables from what they were given. The code lengths come from a two-queue
construction (one sort of the leaves, then the joined nodes are produced in
order), identical in output to the sorted-list one.

The table count comes from the block's symbol count with the reference's
thresholds (compress.c, `sendMTFValues`): under 200 symbols 2 tables, under 600
3, under 1200 4, under 2400 5, otherwise 6. They were not found by measuring.
`TestTableThresholdsSizes` (set `BZIP2_SIZES=1`) scales them and sums the
compressed sizes of 300 chunks of a Go binary and of the tar (sizes relative to
the current thresholds):

| chunks of | x0.5 | x1 | x2 | x4 | x8 |
|---|---|---|---|---|---|
| 256 B | 1.0087 | 1.0000 | 0.8839 | 0.8839 | 0.8839 |
| 1 KiB | 1.0895 | 1.0000 | 0.8956 | 0.8685 | 0.7612 |
| 4 KiB | 1.0013 | 1.0000 | 0.9435 | 0.8750 | 0.8047 |
| 16 KiB | 1.0000 | 1.0000 | 0.9994 | 0.9963 | 0.9751 |

(the Go binary; the tar shows the same trend, 0.84-0.94 at x4). Whole inputs are unchanged at
every scale, since their blocks use six tables anyway. Higher thresholds would
shrink small streams by 5-24%, so the reference's thresholds are not the best
for them; this is left as is here and recorded in the CHANGELOG as a follow-up (choosing
the table count per block, or raising the thresholds).

## Verified by other people's decoders

The encoder's round-trip corpus (15 inputs, from empty to 40 kB) and an archive
of several blocks are read back by two decoders this project did not write:

- **`compress/bzip2`**, which checks both checksums, on every machine, the corpus
  at levels 1 and 9;
- **the reference `bzip2` binary**, the corpus at level 9, including `bzip2 -t`,
  which verifies rather than merely parses. These checks are skipped where the
  program is not installed.

An **empty stream is compared byte for byte** with the reference's, at three
levels: an empty bzip2 file has no block in it, so nothing is left to choose and
the two outputs must be the same bytes. This check too needs the program.

Beyond that, the tests assert what no decoder can: that something was actually
**compressed**. A writer that stored its input verbatim inside a valid frame
would satisfy both judges.

## Two defects worth naming

**The checksum is per BLOCK, and a block can close in the middle of a `Write`.**
Folding the whole call's bytes up front credits the next block's bytes to this
one. Every single-block test passed — with one block the two are the same bytes —
and the standard library said `block checksum mismatch` the moment a second block
existed.

**Rotations can be equal.** A block that is a power of a shorter string has equal
rotations, and no sort can tell them apart. They always share their last byte,
so the transform's output is the same whichever one is chosen; the position of
the original is found from the least rotation. The old doubling sort missed this
at first: `h` doubled past `n` and the shift went out of bounds — three
identical bytes were enough.

## Licence

BSD-3-Clause.
