# Changelog

## Unreleased

- The BWT is built during the final two SA-IS induction scans (after libsais,
  Apache-2.0, `libsais_final_bwt_scan_*_8u`): the scans leave the BWT byte in each
  slot, so the gather over the text is gone. Output is byte-identical to v0.3.0,
  the row included (differential test against the previous path, exhaustive on
  short strings, random, shaped and 900 000-byte blocks, plus a fuzz target).
  Measured on one exclusive core: no significant speed change (end to end 0.999 to
  1.03 of v0.3.0, the block transform alone 0.96 to 1.00), identical allocations.

## v0.3.0

- A decoder 1.6-1.9 times faster than `compress/bzip2` (#11).
