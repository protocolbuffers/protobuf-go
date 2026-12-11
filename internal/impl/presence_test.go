// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"testing"
	"unsafe"
)

func TestPresentInWord(t *testing.T) {
	// RaceDetectHookData precedes the bitmap, as in generated code.
	m := struct {
		_    RaceDetectHookData
		bits [3]uint32
	}{bits: [3]uint32{0x80000001, 0, 0x0000f00f}}
	p := presence{P: unsafe.Pointer(&m.bits)}
	// Word jumps go forward and backward: orderedCoderFields is not sorted by presence index.
	for _, start := range [][]uint32{
		{0, 1, 31, 32, 63, 64, 67, 95, 76, 0, 40, 31, 95, 33, 2, 67},
		{67, 0, 40},
	} {
		idx, word := ^uint32(0), uint32(0)
		for _, num := range start {
			var got bool
			got, idx, word = p.presentInWord(num, idx, word)
			if got != p.Present(num) || idx != num/32 || word != m.bits[num/32] {
				t.Errorf("presentInWord(%d) = %v, %d, %#x; want %v, %d, %#x", num, got, idx, word, p.Present(num), num/32, m.bits[num/32])
			}
		}
	}
}
