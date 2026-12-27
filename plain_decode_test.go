// Copyright (c) 2026, go-compressions
// SPDX-License-Identifier: BSD-3-Clause

package bzip2

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

// plainDecode is a second bzip2 decoder, written from the format and for
// clarity only: a bit at a time, no table shared with the package, not even the
// checksum. It is what decides when the standard library and this package differ,
// so that the verdict of a test does not depend on whether the machine it runs on
// has bzip2(1).
//
// It follows the format where the two libraries are known to differ: a count
// byte ends its run whatever its value, zero included. The format
// gives no meaning to code lengths that leave words unused or ask for more words
// than there are, so what they mean is what the standard library makes of them:
// see plainCode and plainTrie. An output above limit bytes is refused.
func plainDecode(stream []byte, limit int) ([]byte, error) {
	r := &plainBits{data: stream}
	var out []byte
	for first := true; first || r.pos < 8*len(stream); first = false {
		if r.read(24) != 'B'<<16|'Z'<<8|'h' {
			return nil, errors.New("plain: not a stream header")
		}
		level := int(r.read(8)) - '0'
		if level < 1 || level > 9 {
			return nil, errors.New("plain: bad level")
		}
		streamSum := uint32(0)
		for {
			magic := r.read(48)
			if magic == 0x177245385090 {
				break
			}
			if magic != 0x314159265359 {
				return nil, errors.New("plain: bad magic")
			}
			sum := uint32(r.read(32))
			block, err := plainBlock(r, level*100000, limit-len(out))
			if err != nil {
				return nil, err
			}
			if plainCRC(block) != sum {
				return nil, errors.New("plain: block checksum")
			}
			streamSum = (streamSum<<1 | streamSum>>31) ^ sum
			out = append(out, block...)
		}
		if uint32(r.read(32)) != streamSum || r.short {
			return nil, errors.New("plain: stream checksum")
		}
		r.pos = (r.pos + 7) / 8 * 8
	}
	return out, nil
}

// plainBits reads bits, most significant first. Past the end it gives zeros and
// sets short.
type plainBits struct {
	data  []byte
	pos   int
	short bool
}

func (r *plainBits) read(n int) uint64 {
	v := uint64(0)
	for range n {
		v <<= 1
		if r.pos >= 8*len(r.data) {
			r.short = true
			continue
		}
		v |= uint64(r.data[r.pos/8]>>(7-r.pos%8)) & 1
		r.pos++
	}
	return v
}

// plainWord is the code word of a symbol, on 20 bits: see plainCode.
type plainWord struct{ bits, sym int }

// plainNode is a symbol when next is nil twice, else the choice of one bit.
type plainNode struct {
	next [2]*plainNode
	sym  int
}

// plainTrie tells the words apart by their bits from bit down. A bit on which
// all the words agree tells nothing apart, and is not in the stream.
func plainTrie(words []plainWord, bit int) *plainNode {
	if len(words) == 1 {
		return &plainNode{sym: words[0].sym}
	}
	var side [2][]plainWord
	for _, w := range words {
		side[w.bits>>bit&1] = append(side[w.bits>>bit&1], w)
	}
	for _, all := range side {
		if len(all) == len(words) {
			return plainTrie(all, bit-1)
		}
	}
	return &plainNode{next: [2]*plainNode{plainTrie(side[0], bit-1), plainTrie(side[1], bit-1)}}
}

// plainCode is the Huffman code in which symbol s has lengths[s] bits, each from
// 1 to 20.
//
// The words are given out downwards from all ones, the longest first and, within
// a length, the last symbol first; a word of l bits is followed by the one
// 1<<(20-l) below it, modulo 1<<20. The lengths of a complete code give the
// canonical one. For the others this is the rule of the standard library: the
// words are told apart by all their 20 bits, whatever the lengths say, and only
// two equal words are an error.
func plainCode(lengths []int) (*plainNode, error) {
	const all = 1<<20 - 1
	var words []plainWord
	taken := make(map[int]bool)
	word := all
	for l := 20; l > 0; l-- {
		for s := len(lengths) - 1; s >= 0; s-- {
			if lengths[s] != l {
				continue
			}
			if taken[word] {
				return nil, errors.New("plain: two symbols with one word")
			}
			taken[word] = true
			words = append(words, plainWord{word, s})
			word = (word - 1<<(20-l)) & all
		}
	}
	return plainTrie(words, 19), nil
}

func plainBlock(r *plainBits, blockSize, limit int) ([]byte, error) {
	if r.read(1) != 0 {
		return nil, errors.New("plain: randomised block")
	}
	orig := int(r.read(24))

	var front []byte // the move-to-front list
	ranges := r.read(16)
	for hi := range 16 {
		if ranges>>(15-hi)&1 == 0 {
			continue
		}
		used := r.read(16)
		for lo := range 16 {
			if used>>(15-lo)&1 == 1 {
				front = append(front, byte(16*hi+lo))
			}
		}
	}
	if len(front) == 0 {
		return nil, errors.New("plain: no symbols")
	}

	trees := int(r.read(3))
	if trees < 2 || trees > 6 {
		return nil, errors.New("plain: number of trees")
	}
	recent := []int{0, 1, 2, 3, 4, 5}[:trees]
	selectors := make([]int, r.read(15))
	for i := range selectors {
		at := 0
		for r.read(1) == 1 {
			if at++; at == trees {
				return nil, errors.New("plain: selector")
			}
		}
		pick := recent[at]
		copy(recent[1:at+1], recent[:at])
		recent[0] = pick
		selectors[i] = pick
	}

	trie := make([]*plainNode, trees)
	for t := range trie {
		lengths := make([]int, len(front)+2)
		length := int(r.read(5))
		for s := range lengths {
			for {
				if length < 1 || length > 20 {
					return nil, errors.New("plain: code length")
				}
				if r.read(1) == 0 {
					break
				}
				length += 1 - 2*int(r.read(1))
			}
			lengths[s] = length
		}
		var err error
		if trie[t], err = plainCode(lengths); err != nil {
			return nil, err
		}
	}

	// Huffman, zero runs and move-to-front give the last column of the sorted
	// rotations.
	var last []byte
	run, digit := 0, 1
	for n := 0; ; n++ {
		if n/50 >= len(selectors) {
			return nil, errors.New("plain: out of selectors")
		}
		node := trie[selectors[n/50]]
		for node.next[0] != nil {
			node = node.next[r.read(1)]
		}
		if r.short {
			return nil, errors.New("plain: the stream ends in a block")
		}
		sym := node.sym
		if sym < 2 {
			if run += digit << sym; run > blockSize {
				return nil, errors.New("plain: run past the block")
			}
			digit *= 2
			continue
		}
		last = append(last, bytes.Repeat(front[:1], run)...)
		run, digit = 0, 1
		if sym == len(front)+1 {
			break
		}
		b := front[sym-1]
		copy(front[1:sym], front[:sym-1])
		front[0] = b
		if last = append(last, b); len(last) > blockSize {
			return nil, errors.New("plain: block too long")
		}
	}
	if r.short || len(last) > blockSize || orig >= len(last) {
		return nil, errors.New("plain: block")
	}

	// The inverse transform: next[i] is where the i-th byte in sorted order
	// stands in the last column.
	where := make([][]int, 256)
	for i, b := range last {
		where[b] = append(where[b], i)
	}
	var next []int
	for _, w := range where {
		next = append(next, w...)
	}

	var out []byte
	same := 0 // how many equal bytes end out, since the last count byte
	at := orig
	for range last {
		at = next[at]
		b := last[at]
		switch {
		case same == 4:
			out = append(out, bytes.Repeat(out[len(out)-1:], int(b))...)
			same = 0
		case same > 0 && b == out[len(out)-1]:
			out = append(out, b)
			same++
		default:
			out = append(out, b)
			same = 1
		}
		if len(out) > limit {
			return nil, errors.New("plain: output above the limit")
		}
	}
	return out, nil
}

// plainCRC is the checksum of the format: CRC-32, polynomial 0x04c11db7, most
// significant bit first.
func plainCRC(p []byte) uint32 {
	c := ^uint32(0)
	for _, b := range p {
		c ^= uint32(b) << 24
		for range 8 {
			if c>>31 == 1 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
	}
	return ^c
}

// arbitrate judges what this package made of a stream on which the standard
// library gave something else. It returns nil when this package is right.
func arbitrate(stream, got []byte, gerr error) error {
	if gerr != nil {
		return fmt.Errorf("refused with %q what the standard library reads", gerr)
	}
	plain, err := plainDecode(stream, diffLimit)
	if err != nil {
		return fmt.Errorf("accepted what the plain decoder refuses with %q", err)
	}
	if !bytes.Equal(plain, got) {
		return fmt.Errorf("gave %d bytes that are not the %d of the plain decoder", len(got), len(plain))
	}
	return nil
}

// zeroCountFound is a stream the fuzzer found: eight A's whose run ends in a
// count of zero, in a Huffman code with unused words. The standard library fails
// on it, bzip2(1) refuses it, and it once passed or failed according to whether
// the machine had bzip2(1).
const zeroCountFound = "BZh11AY&SY\xf5\x9a\x90:\x00\x00\x04D\x00@\x00 \x00 \x00a)\xa0aZ\x13\x8b\xb9\"\x9c(Hz\xcdH\x1d0"

func TestPlainDecodeReadsTheCorpus(t *testing.T) {
	for _, c := range corpus {
		if len(c.data) > diffLimit {
			continue
		}
		stream := compressed(t, c.data, 1)
		got, err := plainDecode(stream, diffLimit)
		if err != nil || !bytes.Equal(got, c.data) {
			t.Errorf("%s: %d bytes of %d, err %v", c.name, len(got), len(c.data), err)
		}
	}
	one, two := compressed(t, []byte("one"), 1), compressed(t, []byte("two"), 9)
	if got, err := plainDecode(append(bytes.Clone(one), two...), diffLimit); err != nil || string(got) != "onetwo" {
		t.Errorf("two streams: %q, err %v", got, err)
	}
}

// TestPlainDecodeRefusesDamage: no single flipped bit of a one-block stream may
// be read as other data, nor any prefix as a whole stream.
func TestPlainDecodeRefusesDamage(t *testing.T) {
	data := []byte("hello, hello, hello")
	stream := compressed(t, data, 1)
	for i := range 8 * len(stream) {
		b := bytes.Clone(stream)
		b[i/8] ^= 0x80 >> (i % 8)
		if got, err := plainDecode(b, diffLimit); err == nil && !bytes.Equal(got, data) {
			t.Errorf("bit %d flipped: read as %q", i, got)
		}
	}
	for n := range len(stream) {
		if got, err := plainDecode(stream[:n], diffLimit); err == nil {
			t.Errorf("prefix of %d bytes: read as %q", n, got)
		}
	}
	if _, err := plainDecode(stream, len(data)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, err := plainDecode(stream, len(data)-1); err == nil {
		t.Error("one byte above the limit: accepted")
	}
}

// paths writes in codes and lengths the bits that lead to each symbol under n.
func (n *plainNode) paths(code uint32, length uint8, codes []uint32, lengths []uint8) {
	if n.next[0] == nil {
		codes[n.sym], lengths[n.sym] = code, length
		return
	}
	for bit, next := range n.next {
		next.paths(code<<1|uint32(bit), length+1, codes, lengths)
	}
}

// TestPlainCodeIsTheirs takes every set of four code lengths from 1 to 5,
// complete or not. The standard library and this package must read back what is
// written in the code plainCode makes of the set, and must refuse the set when
// plainCode does. The data has no count of zero, so all of them must agree on it.
func TestPlainCodeIsTheirs(t *testing.T) {
	const sets = 5 * 5 * 5 * 5
	// Runs below four carry no count, so these bytes are their own coding.
	data := []byte("A\x00\x00AAA\x00AA\x00\x00\x00A\x00A")
	bwt, _ := transform(data)
	if syms, used := moveToFront(bwt); len(used) != 2 || !slices.Contains(syms, 0) ||
		!slices.Contains(syms, 1) || !slices.Contains(syms, 2) {
		t.Fatalf("the data does not use all four symbols: %v", syms)
	}
	// Eight A's whose run ends in a count of zero: the standard library is wrong
	// on these, and the arbiter decides.
	zero, eight := []byte("AAAA\x00AAAA\x00"), bytes.Repeat([]byte("A"), 8)

	accepted := 0
	for set := range sets {
		want := []int{1 + set%5, 1 + set/5%5, 1 + set/25%5, 1 + set/125}
		hdr := make([]uint8, 4)
		for s, l := range want {
			hdr[s] = uint8(l)
		}
		codes, lengths := make([]uint32, 4), slices.Clone(hdr)
		root, refused := plainCode(want)
		if refused == nil {
			accepted++
			root.paths(0, 0, codes, lengths)
		}
		stream := craftCoded(data, data, hdr, lengths, codes)
		for _, d := range []struct {
			name string
			r    io.Reader
		}{
			{"the standard library", stdbzip2.NewReader(bytes.NewReader(stream))},
			{"this package", NewReader(bytes.NewReader(stream))},
		} {
			got, err := io.ReadAll(d.r)
			if refused != nil {
				if err == nil || !strings.Contains(err.Error(), "equal symbols in Huffman tree") {
					t.Errorf("lengths %v: plainCode says %q, %s says %v", want, refused, d.name, err)
				}
				continue
			}
			if err != nil || !bytes.Equal(got, data) {
				t.Errorf("lengths %v: %s read %q, err %v", want, d.name, got, err)
			}
		}
		if refused != nil {
			continue
		}
		stream = craftCoded(zero, eight, hdr, lengths, codes)
		got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
		if !bytes.Equal(got, eight) {
			t.Errorf("lengths %v: %q instead of eight A's", want, got)
		}
		if err := arbitrate(stream, got, err); err != nil {
			t.Errorf("lengths %v: this package %v", want, err)
		}
	}
	if accepted != 602 {
		t.Errorf("%d sets of lengths make a code, of %d; want 602", accepted, sets)
	}
}

// TestArbitrate: the arbiter accepts the right bytes and nothing else, whatever
// programs the machine has.
func TestArbitrate(t *testing.T) {
	eight := bytes.Repeat([]byte("A"), 8)
	for _, stream := range [][]byte{
		zeroCountStream(),
		[]byte(zeroCountFound),
		// Code lengths 3 2 2 2, then 3 3 3 1: words are left over.
		[]byte("BZh11AY&SY\xf5\x9a\x90:\x00\x00\x04D\x00@\x00 \x00 \x00!\xb06/\xfd\xf0\xbb\x92)\u0084\x87\xacԁ\xd0"),
		[]byte("BZh11AY&SY\xf5\x9a\x90:\x00\x00\x04D\x00@\x00 \x00 \x00!\x8f\f{WAw$S\x85\t\x0fY\xa9\x03\xa0"),
		// Code lengths 3 2 1 1: more words than there are, no two the same.
		[]byte("BZh11AY&SY\xf5\x9a\x90:\x00\x00\x04D\x00@\x00 \x00 \x00!\xb6\r\xb1\xffx]\xc9\x14\xe1BC\xd6j@\xe8"),
	} {
		if err := arbitrate(stream, eight, nil); err != nil {
			t.Errorf("the right bytes: %v", err)
		}
		if arbitrate(stream, eight[:7], nil) == nil {
			t.Error("seven bytes of eight: accepted")
		}
		if arbitrate(stream, []byte("AAAABAAA"), nil) == nil {
			t.Error("a wrong byte: accepted")
		}
		if arbitrate(stream, eight, io.ErrUnexpectedEOF) == nil {
			t.Error("a refusal: accepted")
		}
		if arbitrate(stream[:len(stream)-1], eight, nil) == nil {
			t.Error("a truncated stream: accepted")
		}
		agree(t, "zero count", stream)
	}
}
