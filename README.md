<p align="center"><img src="https://raw.githubusercontent.com/go-compressions/brand/main/social/go-compressions-bzip2.png" alt="go-compressions/bzip2" width="720"></p>

# bzip2

The **encoder** Go's standard library does not have — pure Go, `CGO_ENABLED=0`,
builds for every target Go builds for.

```go
z := bzip2.NewWriter(f)
io.Copy(z, src)
z.Close()          // the stream is complete only after this returns
```

`compress/bzip2` decompresses and nothing more, so a Go program that can *read* a
`.tar.bz2` cannot *write* one, and the usual answer is to shell out to the bzip2
binary: a C program, an external dependency, and absent on most cross-compilation
targets.

There is **no decoder here on purpose**. The standard library's is correct,
maintained and already everywhere; a second one would be a duplicate whose only
distinction is being ours.

## Untrusted input

The encoder takes arbitrary bytes and has no decoder, so there is no size field
to trust; the question is what the input can make it hold or spend.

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
  8 MiB of one byte, of period 2, 7 or 255, of a Fibonacci word, take 23-185 ms
  where the reference `bzip2 -9` takes 63-1365 ms. The old prefix-doubling sort
  is kept in the tests as the oracle, and a fuzz target compares the two.
- The sorter's arrays (about 9 bytes per block byte at most) belong to the
  `Writer` and are reused by every block.
- `FuzzRoundTrip` (arbitrary bytes, split and level) is read back by the standard
  library's decoder, which checks both checksums.

## Levels are a block size

`NewWriterLevel(w, 1..9)` sets the block size, 100 KiB to 900 KiB — not an effort
setting. bzip2 does the same work either way; a bigger block just gives the
transform more to find redundancy in.

## How good is it

Within about 1% of the reference on large inputs, against bzip2 1.0.8 -9:
+0.01% on a 17 MB Go binary (6 456 597 bytes against 6 455 953), +0.95% on 33 MB
of Go source in a tar (4 271 206 against 4 231 028), -0.05% on random bytes.
Before the multi-table coder the gap was +2.8% on the binary, +5.6% on the tar
and +2.7% on 100 KiB of text.

Speed, single core, against `bzip2 -9` 1.0.8: faster on text, random and
repetitive input, and within about 2.5% of it on a Go binary (0.975 of its speed
there). Measured on one exclusive core (two hardware threads) of a shared
build host, Go 1.27.5, medians of 7 interleaved rounds, 1-minute load 7 to 9,
the reference being `bzip2 -9`; "before" is the previous prefix-doubling sort,
run on the same inputs in the same rounds. Times in ms:

| input | before | now | `bzip2 -9` | before/now | reference/now |
|---|---|---|---|---|---|
| text, 100 KiB | 8.97 | 4.63 | 5.48 | 1.94 | 1.18 |
| Go binary, 23.6 MB | 2368 | 1193 | 1164 | 1.98 | 0.975 |
| text tar, 17.0 MB | 1563 | 513 | 1067 | 3.05 | 2.08 |
| random, 8 MiB | 714 | 523 | 559 | 1.37 | 1.07 |
| equal bytes, 8 MiB | 44.0 | 23.5 | 49.9 | 1.87 | 2.12 |
| period 2, 8 MiB | 721 | 141 | 879 | 5.11 | 6.24 |
| Fibonacci, 8 MiB | 1092 | 184 | 1295 | 5.93 | 7.03 |

The worst case is linear: the repetitive inputs above are the ones the old sort
handled worst.

Each block uses two to six Huffman tables, more of them for longer blocks. The
groups of fifty symbols start spread over the tables in order, and four passes
then move every group to the table that codes it in the fewest bits and rebuild
the tables from what they were given. The speed figures above were measured
before this stage; with it, on one core of the benchmark host in 3 interleaved
rounds, the Go binary takes about 925 ms against 820 ms for `bzip2 -9` (0.89 of
its speed, down from 0.975) and the tar 1341 ms against 2038 ms (1.52 of its
speed).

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
