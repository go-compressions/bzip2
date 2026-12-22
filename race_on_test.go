// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

//go:build race

package bzip2

// freshBound is the most allocations a fresh Reader may make to decode one
// stream: 5 measured with the race detector, which adds one.
const freshBound = 5
