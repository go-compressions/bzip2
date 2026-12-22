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

and the decoder allocates 0 times per stream when the Reader is reused through
`Reset` (5 on amd64 and 6 on arm64 for a fresh `NewReader`, which allocates its buffers), as measured by
`TestAllocationsPerStream` with the source reader reset rather than counted,
instead of 400-800 for the standard library's. The Huffman tables are a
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
- **Against the `bzip2` program**, this decoder and `compress/bzip2` agree with
  each other and both differ from it twice: bytes after the last stream are an
  error here, where `bzip2 -dc` ignores them and exits 0; and a Huffman code
  that is incomplete is decoded here, where `bzip2` refuses it.

A fuzz target decodes arbitrary bytes with this package and with
`compress/bzip2`. It compares the bytes when both succeed and nothing else when
both fail (neither the bytes delivered before the error nor its text); when only
one fails, or the bytes differ, it asks the `bzip2` program, and it fails unless
the stream is one of the two differences above. Without the program, the one
seed that needs it is judged by a recorded expectation.

## Untrusted input

The encoder's question is what its input can make it hold or spend; the
decoder's is what a header can make it allocate.

- **Memory is fixed by the level**, not by the input: one block buffer of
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

Every archive in the tests is read back by two decoders this project did not
write:

- **`compress/bzip2`**, which checks both checksums;
- **the reference `bzip2` binary**, including `bzip2 -t`, which verifies rather
  than merely parses.

An **empty stream is compared byte for byte** with the reference's, at three
levels: an empty bzip2 file has no block in it, so nothing is left to choose and
the two outputs must be the same bytes.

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
