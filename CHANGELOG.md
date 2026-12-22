# Changelog

## Unreleased (proposed v0.3.1)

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

### Known defect

- Speed against `bzip2 -9` 1.0.8 on a Go binary: 1410 ms against 1225 ms
  (0.87 of its speed, single core, AMD EPYC 7702). The multi-table stage costs
  the time; fewer passes cost bytes. Open. Sizes are within +0.02% (binary) and
  +0.93% (tar) of the reference.
- Small streams: higher table-count thresholds would shrink them by 5-24%.
  Follow-up, not done in this change: choose the table count per block, or
  raise the thresholds (measurement in the README).
