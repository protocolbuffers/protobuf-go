// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"unicode/utf8"
	"unsafe"
)

const asciiMask64 = 0x8080808080808080
const asciiMask32 = 0x80808080

// copyAndValidateUTF8String copies s into dst (len(dst) >= len(s)) while validating
// UTF-8 in a single SWAR pass. For ASCII strings of 1..16 bytes it uses 1-2 unaligned
// register loads/stores with zero memmove or utf8.ValidString calls.
func copyAndValidateUTF8String(dst []byte, s string) bool {
	n := len(s)
	if n == 0 {
		return true
	}
	sp := unsafe.Pointer(unsafe.StringData(s))
	dp := unsafe.Pointer(unsafe.SliceData(dst))
	if n >= 8 {
		if n <= 16 {
			w0 := *(*uint64)(sp)
			w1 := *(*uint64)(unsafe.Add(sp, n-8))
			*(*uint64)(dp) = w0
			*(*uint64)(unsafe.Add(dp, n-8)) = w1
			if (w0|w1)&asciiMask64 == 0 {
				return true
			}
			return utf8.ValidString(s)
		}
		var acc uint64
		i := 0
		for ; i+16 <= n; i += 16 {
			w0 := *(*uint64)(unsafe.Add(sp, i))
			w1 := *(*uint64)(unsafe.Add(sp, i+8))
			*(*uint64)(unsafe.Add(dp, i)) = w0
			*(*uint64)(unsafe.Add(dp, i+8)) = w1
			acc |= w0 | w1
		}
		if i+8 < n {
			w0 := *(*uint64)(unsafe.Add(sp, i))
			*(*uint64)(unsafe.Add(dp, i)) = w0
			acc |= w0
		}
		wl := *(*uint64)(unsafe.Add(sp, n-8))
		*(*uint64)(unsafe.Add(dp, n-8)) = wl
		if (acc|wl)&asciiMask64 == 0 {
			return true
		}
		return utf8.ValidString(s)
	}
	if n >= 4 {
		w0 := *(*uint32)(sp)
		w1 := *(*uint32)(unsafe.Add(sp, n-4))
		*(*uint32)(dp) = w0
		*(*uint32)(unsafe.Add(dp, n-4)) = w1
		if (w0|w1)&asciiMask32 == 0 {
			return true
		}
		return utf8.ValidString(s)
	}
	b0 := s[0]
	*(*byte)(dp) = b0
	acc := b0
	if n >= 2 {
		b1 := s[1]
		*(*byte)(unsafe.Add(dp, 1)) = b1
		acc |= b1
		if n == 3 {
			b2 := s[2]
			*(*byte)(unsafe.Add(dp, 2)) = b2
			acc |= b2
		}
	}
	if acc < utf8.RuneSelf {
		return true
	}
	return utf8.ValidString(s)
}

// copyAndValidateUTF8Bytes copies src into dst (len(dst) >= len(src)) while validating
// UTF-8 in a single SWAR pass.
func copyAndValidateUTF8Bytes(dst, src []byte) bool {
	n := len(src)
	if n == 0 {
		return true
	}
	sp := unsafe.Pointer(unsafe.SliceData(src))
	dp := unsafe.Pointer(unsafe.SliceData(dst))
	if n >= 8 {
		if n <= 16 {
			w0 := *(*uint64)(sp)
			w1 := *(*uint64)(unsafe.Add(sp, n-8))
			*(*uint64)(dp) = w0
			*(*uint64)(unsafe.Add(dp, n-8)) = w1
			if (w0|w1)&asciiMask64 == 0 {
				return true
			}
			return utf8.Valid(src)
		}
		var acc uint64
		i := 0
		for ; i+16 <= n; i += 16 {
			w0 := *(*uint64)(unsafe.Add(sp, i))
			w1 := *(*uint64)(unsafe.Add(sp, i+8))
			*(*uint64)(unsafe.Add(dp, i)) = w0
			*(*uint64)(unsafe.Add(dp, i+8)) = w1
			acc |= w0 | w1
		}
		if i+8 < n {
			w0 := *(*uint64)(unsafe.Add(sp, i))
			*(*uint64)(unsafe.Add(dp, i)) = w0
			acc |= w0
		}
		wl := *(*uint64)(unsafe.Add(sp, n-8))
		*(*uint64)(unsafe.Add(dp, n-8)) = wl
		if (acc|wl)&asciiMask64 == 0 {
			return true
		}
		return utf8.Valid(src)
	}
	if n >= 4 {
		w0 := *(*uint32)(sp)
		w1 := *(*uint32)(unsafe.Add(sp, n-4))
		*(*uint32)(dp) = w0
		*(*uint32)(unsafe.Add(dp, n-4)) = w1
		if (w0|w1)&asciiMask32 == 0 {
			return true
		}
		return utf8.Valid(src)
	}
	b0 := src[0]
	*(*byte)(dp) = b0
	acc := b0
	if n >= 2 {
		b1 := src[1]
		*(*byte)(unsafe.Add(dp, 1)) = b1
		acc |= b1
		if n == 3 {
			b2 := src[2]
			*(*byte)(unsafe.Add(dp, 2)) = b2
			acc |= b2
		}
	}
	if acc < utf8.RuneSelf {
		return true
	}
	return utf8.Valid(src)
}

// validUTF8String validates ASCII strings using 2-load SWAR checks (1..16 bytes)
// or 16-byte SWAR chunks (>16 bytes), falling back to utf8.ValidString on non-ASCII.
func validUTF8String(s string) bool {
	n := len(s)
	if n == 0 {
		return true
	}
	p := unsafe.Pointer(unsafe.StringData(s))
	if n >= 8 {
		if n <= 16 {
			if (*(*uint64)(p)|*(*uint64)(unsafe.Add(p, n-8)))&asciiMask64 == 0 {
				return true
			}
			return utf8.ValidString(s)
		}
		i := 0
		for ; i+16 <= n; i += 16 {
			if (*(*uint64)(unsafe.Add(p, i))|*(*uint64)(unsafe.Add(p, i+8)))&asciiMask64 != 0 {
				return utf8.ValidString(s[i:])
			}
		}
		if (*(*uint64)(unsafe.Add(p, n-8)))&asciiMask64 == 0 && (i+8 >= n || (*(*uint64)(unsafe.Add(p, i)))&asciiMask64 == 0) {
			return true
		}
		return utf8.ValidString(s[i:])
	}
	if n >= 4 {
		if (*(*uint32)(p)|*(*uint32)(unsafe.Add(p, n-4)))&asciiMask32 == 0 {
			return true
		}
		return utf8.ValidString(s)
	}
	acc := s[0] | s[n-1]
	if n == 3 {
		acc |= s[1]
	}
	if acc < utf8.RuneSelf {
		return true
	}
	return utf8.ValidString(s)
}

// validUTF8Bytes is the []byte counterpart of validUTF8String.
func validUTF8Bytes(b []byte) bool {
	n := len(b)
	if n == 0 {
		return true
	}
	p := unsafe.Pointer(unsafe.SliceData(b))
	if n >= 8 {
		if n <= 16 {
			if (*(*uint64)(p)|*(*uint64)(unsafe.Add(p, n-8)))&asciiMask64 == 0 {
				return true
			}
			return utf8.Valid(b)
		}
		i := 0
		for ; i+16 <= n; i += 16 {
			if (*(*uint64)(unsafe.Add(p, i))|*(*uint64)(unsafe.Add(p, i+8)))&asciiMask64 != 0 {
				return utf8.Valid(b[i:])
			}
		}
		if (*(*uint64)(unsafe.Add(p, n-8)))&asciiMask64 == 0 && (i+8 >= n || (*(*uint64)(unsafe.Add(p, i)))&asciiMask64 == 0) {
			return true
		}
		return utf8.Valid(b[i:])
	}
	if n >= 4 {
		if (*(*uint32)(p)|*(*uint32)(unsafe.Add(p, n-4)))&asciiMask32 == 0 {
			return true
		}
		return utf8.Valid(b)
	}
	acc := b[0] | b[n-1]
	if n == 3 {
		acc |= b[1]
	}
	if acc < utf8.RuneSelf {
		return true
	}
	return utf8.Valid(b)
}
