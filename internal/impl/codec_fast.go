// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"encoding/binary"
	"math"
	"math/bits"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/internal/errors"
	"google.golang.org/protobuf/internal/flags"
	"google.golang.org/protobuf/internal/genid"
	"google.golang.org/protobuf/internal/strs"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type fastOp uint8

const (
	opFallback fastOp = iota
	opBoolNoZero
	opInt32NoZero
	opSint32NoZero
	opUint32NoZero
	opInt64NoZero
	opSint64NoZero
	opUint64NoZero
	opSfixed32NoZero
	opFixed32NoZero
	opFloatNoZero
	opSfixed64NoZero
	opFixed64NoZero
	opDoubleNoZero
	opStringNoZeroUTF8
	opStringNoZero
	opBytesNoZero
	opMessage
	opMessageSlice
	opStringSliceUTF8
	opStringSlice
	opMapStringStringUTF8
	opMapStringStringNoUTF8
	opDoublePackedSlice
	opFloatPackedSlice
	opInt64PackedSlice
	opFixed64PackedSlice
	opSfixed64PackedSlice
	opFixed32PackedSlice
	opSfixed32PackedSlice
)

var fastTypeMapStringString = reflect.TypeFor[map[string]string]()

var isLittleEndian = func() bool {
	var x uint16 = 0x0102
	return *(*byte)(unsafe.Pointer(&x)) == 0x02
}()

// stringSlab coalesces many small decoded string allocations into contiguous
// noscan byte chunks (<= 1 KiB each), eliminating per-string mallocgc calls
// and keeping worst-case memory retention bounded while never aliasing wire input.
type stringSlab struct {
	buf  []byte
	off  int
	hint int
	seen bool
}

func (s *stringSlab) allocUTF8String(sb []byte) (string, bool) {
	n := len(sb)
	if n == 0 {
		return "", true
	}
	if n > 512 {
		if !validUTF8Bytes(sb) {
			return "", false
		}
		return string(sb), true
	}
	if len(s.buf)-s.off < n {
		if s.buf == nil && s.hint > 1024 && !s.seen {
			s.seen = true
			if !validUTF8Bytes(sb) {
				return "", false
			}
			return string(sb), true
		}
		capSz := s.hint
		if capSz > 1024 {
			capSz = 1024
		}
		if capSz < n {
			capSz = n
		}
		s.buf = make([]byte, capSz)
		s.off = 0
	}
	off := s.off
	if !copyAndValidateUTF8Bytes(s.buf[off:], sb) {
		return "", false
	}
	s.off = off + n
	return unsafe.String(&s.buf[off], n), true
}

func (s *stringSlab) allocString(sb []byte) string {
	n := len(sb)
	if n > 0 && len(s.buf)-s.off >= n {
		off := s.off
		copy(s.buf[off:], sb)
		s.off = off + n
		return unsafe.String(&s.buf[off], n)
	}
	return s.allocStringSlow(sb)
}

//go:noinline
func (s *stringSlab) allocStringSlow(sb []byte) string {
	n := len(sb)
	if n == 0 {
		return ""
	}
	if n > 512 {
		return string(sb)
	}
	if s.buf == nil && s.hint > 1024 && !s.seen {
		s.seen = true
		return string(sb)
	}
	capSz := s.hint
	if capSz > 1024 {
		capSz = 1024
	}
	if capSz < n {
		capSz = n
	}
	s.buf = make([]byte, capSz)
	copy(s.buf, sb)
	s.off = n
	return unsafe.String(&s.buf[0], n)
}

// countConsecutiveLenDelim counts how many consecutive length-delimited fields
// with the same 1-byte tagByte start at b (where the first tagByte was already consumed).
func countConsecutiveLenDelim(b []byte, tagByte byte) int {
	count := 1
	i := 0
	blen := len(b)
	for {
		if i >= blen {
			return count
		}
		var l uint64
		if b[i] < 0x80 {
			l = uint64(b[i])
			i++
		} else {
			var n int
			l, n = protowire.ConsumeVarint(b[i:])
			if n < 0 {
				return count
			}
			i += n
		}
		if l > uint64(blen-i) {
			return count
		}
		i += int(l)
		if i >= blen || b[i] != tagByte {
			return count
		}
		i++
		count++
	}
}

const (
	fastFlagHasInitCheck uint8 = 1 << 0
	fastFlagIsPointer    uint8 = 1 << 1
)

// fastField is a compact 32-byte field descriptor packed contiguously in memory
// (2 fields per 64-byte cache line) so the table-driven VM loop avoids pointer
// chasing and indirect function calls for common field types while keeping a
// single tiny L1i-resident interpreter loop shared across all message types.
type fastField struct {
	offset  uint32          // byte offset into message struct
	wiretag uint32          // pre-encoded varint tag (max proto field number fits in uint32)
	tagsize uint8           // varint byte length of wiretag
	op      fastOp          // inline VM opcode
	flags   uint8           // fastFlag* bits
	_       uint8           // padding
	mi      *MessageInfo    // child MessageInfo (for opMessage / opMessageSlice)
	cf      *coderFieldInfo // fallback coderFieldInfo
}

var errSizeMismatch = errors.New("size mismatch")
var errFallbackTwoPass = errors.New("fallback two pass")

func classifyFastOp(fd protoreflect.FieldDescriptor, ft reflect.Type, childMI *MessageInfo) fastOp {
	if ft == nil {
		return opFallback
	}
	if fd.ContainingOneof() != nil && !fd.ContainingOneof().IsSynthetic() {
		return opFallback
	}
	switch {
	case fd.IsMap():
		if ft == fastTypeMapStringString && fd.MapKey().Kind() == protoreflect.StringKind && fd.MapValue().Kind() == protoreflect.StringKind {
			keyUTF8 := strs.EnforceUTF8(fd.MapKey())
			valUTF8 := strs.EnforceUTF8(fd.MapValue())
			if keyUTF8 && valUTF8 {
				return opMapStringStringUTF8
			}
			if !keyUTF8 && !valUTF8 {
				return opMapStringStringNoUTF8
			}
		}
		return opFallback
	case fd.Cardinality() == protoreflect.Repeated:
		if ft.Kind() != reflect.Slice {
			return opFallback
		}
		et := ft.Elem()
		switch fd.Kind() {
		case protoreflect.MessageKind:
			if childMI != nil {
				return opMessageSlice
			}
		case protoreflect.StringKind:
			if et.Kind() == reflect.String {
				if strs.EnforceUTF8(fd) {
					return opStringSliceUTF8
				}
				return opStringSlice
			}
		case protoreflect.DoubleKind:
			if fd.IsPacked() && et.Kind() == reflect.Float64 {
				return opDoublePackedSlice
			}
		case protoreflect.FloatKind:
			if fd.IsPacked() && et.Kind() == reflect.Float32 {
				return opFloatPackedSlice
			}
		case protoreflect.Int64Kind:
			if fd.IsPacked() && et.Kind() == reflect.Int64 {
				return opInt64PackedSlice
			}
		case protoreflect.Fixed64Kind:
			if fd.IsPacked() && et.Kind() == reflect.Uint64 {
				return opFixed64PackedSlice
			}
		case protoreflect.Sfixed64Kind:
			if fd.IsPacked() && et.Kind() == reflect.Int64 {
				return opSfixed64PackedSlice
			}
		case protoreflect.Fixed32Kind:
			if fd.IsPacked() && et.Kind() == reflect.Uint32 {
				return opFixed32PackedSlice
			}
		case protoreflect.Sfixed32Kind:
			if fd.IsPacked() && et.Kind() == reflect.Int32 {
				return opSfixed32PackedSlice
			}
		}
		return opFallback
	case fd.Kind() == protoreflect.MessageKind:
		if childMI != nil {
			return opMessage
		}
		return opFallback
	case !fd.HasPresence() && fd.ContainingOneof() == nil:
		switch fd.Kind() {
		case protoreflect.BoolKind:
			if ft.Kind() == reflect.Bool {
				return opBoolNoZero
			}
		case protoreflect.EnumKind, protoreflect.Int32Kind:
			if ft.Kind() == reflect.Int32 {
				return opInt32NoZero
			}
		case protoreflect.Sint32Kind:
			if ft.Kind() == reflect.Int32 {
				return opSint32NoZero
			}
		case protoreflect.Uint32Kind:
			if ft.Kind() == reflect.Uint32 {
				return opUint32NoZero
			}
		case protoreflect.Int64Kind:
			if ft.Kind() == reflect.Int64 {
				return opInt64NoZero
			}
		case protoreflect.Sint64Kind:
			if ft.Kind() == reflect.Int64 {
				return opSint64NoZero
			}
		case protoreflect.Uint64Kind:
			if ft.Kind() == reflect.Uint64 {
				return opUint64NoZero
			}
		case protoreflect.Sfixed32Kind:
			if ft.Kind() == reflect.Int32 {
				return opSfixed32NoZero
			}
		case protoreflect.Fixed32Kind:
			if ft.Kind() == reflect.Uint32 {
				return opFixed32NoZero
			}
		case protoreflect.FloatKind:
			if ft.Kind() == reflect.Float32 {
				return opFloatNoZero
			}
		case protoreflect.Sfixed64Kind:
			if ft.Kind() == reflect.Int64 {
				return opSfixed64NoZero
			}
		case protoreflect.Fixed64Kind:
			if ft.Kind() == reflect.Uint64 {
				return opFixed64NoZero
			}
		case protoreflect.DoubleKind:
			if ft.Kind() == reflect.Float64 {
				return opDoubleNoZero
			}
		case protoreflect.StringKind:
			if ft.Kind() == reflect.String {
				if strs.EnforceUTF8(fd) {
					return opStringNoZeroUTF8
				}
				return opStringNoZero
			}
		case protoreflect.BytesKind:
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Uint8 {
				return opBytesNoZero
			}
		}
	}
	return opFallback
}

func (mi *MessageInfo) initFastTables() {
	if mi.GoReflectType != nil && mi.GoReflectType.Kind() == reflect.Ptr {
		mi.elemType = mi.GoReflectType.Elem()
		mi.elemSliceType = reflect.SliceOf(mi.elemType)
		mi.elemSize = mi.elemType.Size()
	}
	if mi.isMessageSet || mi.presenceOffset.IsValid() || mi.lazyOffset.IsValid() {
		return
	}
	fields := mi.Desc.Fields()
	n := len(mi.orderedCoderFields)
	mi.fastFields = make([]fastField, n)
	allFast := !mi.extensionOffset.IsValid()
	strFieldScore := 0
	for i, cf := range mi.orderedCoderFields {
		fd := fields.ByNumber(cf.num)
		var op fastOp
		if fd != nil {
			op = classifyFastOp(fd, cf.ft, cf.mi)
		}
		if cf.funcs.marshal == nil || cf.funcs.size == nil || cf.funcs.unmarshal == nil {
			op = opFallback
		}
		if op == opFallback {
			allFast = false
		}
		switch op {
		case opStringNoZeroUTF8, opStringNoZero:
			strFieldScore++
		case opStringSliceUTF8, opStringSlice, opMapStringStringUTF8, opMapStringStringNoUTF8, opMessage, opMessageSlice:
			strFieldScore += 2
		}
		var fl uint8
		if cf.funcs.isInit != nil {
			fl |= fastFlagHasInitCheck
		}
		if cf.isPointer {
			fl |= fastFlagIsPointer
		}
		mi.fastFields[i] = fastField{
			offset:  uint32(cf.offset),
			wiretag: uint32(cf.wiretag),
			tagsize: uint8(cf.tagsize),
			op:      op,
			flags:   fl,
			mi:      cf.mi,
			cf:      cf,
		}
	}
	mi.canFastVM = true
	mi.canFastBackward = allFast && mi.sizecacheOffset.IsValid()
	mi.hasMultiStrings = strFieldScore >= 2
	if !mi.needsInitCheck {
		mi.methods.Flags |= flags.SupportNoInitCheck
	}
	if mi.canFastBackward {
		mi.methods.Flags |= flags.SupportMarshalOnePass
	}

	// Build contiguous dense lookup table for Unmarshal.
	mi.denseFast = make([]fastField, len(mi.denseCoderFields))
	for i := range mi.fastFields {
		f := &mi.fastFields[i]
		num := int(f.cf.num)
		if num < len(mi.denseFast) {
			mi.denseFast[num] = *f
		}
	}
}

// sizeVarintFast computes varint encoded length in 2 instructions (CLZ + multiply/shift).
func sizeVarintFast(x uint64) int {
	return int(9*uint32(bits.Len64(x))+64) / 64
}

func (mi *MessageInfo) sizePointerFast(p pointer, opts marshalOptions) (size int) {
	if mi.extensionOffset.IsValid() {
		e := p.Apply(mi.extensionOffset).Extensions()
		size += mi.sizeExtensions(e, opts)
	}
	base := p.p
	ff := mi.fastFields
	for i := range ff {
		f := &ff[i]
		fp := unsafe.Add(base, uintptr(f.offset))
		switch f.op {
		case opStringNoZeroUTF8, opStringNoZero:
			v := *(*string)(fp)
			if len(v) > 0 {
				size += int(f.tagsize) + sizeVarintFast(uint64(len(v))) + len(v)
			}
		case opInt64NoZero:
			v := *(*int64)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(uint64(v))
			}
		case opUint64NoZero:
			v := *(*uint64)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(v)
			}
		case opInt32NoZero:
			v := *(*int32)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(uint64(v))
			}
		case opUint32NoZero:
			v := *(*uint32)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(uint64(v))
			}
		case opBoolNoZero:
			if *(*bool)(fp) {
				size += int(f.tagsize) + 1
			}
		case opDoubleNoZero, opFixed64NoZero, opSfixed64NoZero:
			if *(*uint64)(fp) != 0 {
				size += int(f.tagsize) + 8
			}
		case opFloatNoZero, opFixed32NoZero, opSfixed32NoZero:
			if *(*uint32)(fp) != 0 {
				size += int(f.tagsize) + 4
			}
		case opSint32NoZero:
			v := *(*int32)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(protowire.EncodeZigZag(int64(v)))
			}
		case opSint64NoZero:
			v := *(*int64)(fp)
			if v != 0 {
				size += int(f.tagsize) + sizeVarintFast(protowire.EncodeZigZag(v))
			}
		case opBytesNoZero:
			v := *(*[]byte)(fp)
			if len(v) > 0 {
				size += int(f.tagsize) + sizeVarintFast(uint64(len(v))) + len(v)
			}
		case opMessage:
			cp := *(*unsafe.Pointer)(fp)
			if cp != nil {
				cs := f.mi.sizePointer(pointer{p: cp}, opts)
				size += int(f.tagsize) + sizeVarintFast(uint64(cs)) + cs
			}
		case opMessageSlice:
			s := *(*[]pointer)(fp)
			ts := int(f.tagsize)
			cmi := f.mi
			for _, v := range s {
				cs := cmi.sizePointer(v, opts)
				size += ts + sizeVarintFast(uint64(cs)) + cs
			}
		case opStringSliceUTF8, opStringSlice:
			s := *(*[]string)(fp)
			ts := int(f.tagsize)
			for _, v := range s {
				size += ts + sizeVarintFast(uint64(len(v))) + len(v)
			}
		case opMapStringStringUTF8, opMapStringStringNoUTF8:
			m := *(*map[string]string)(fp)
			if len(m) > 0 {
				ts := int(f.tagsize)
				for k, v := range m {
					es := 1 + sizeVarintFast(uint64(len(k))) + len(k) + 1 + sizeVarintFast(uint64(len(v))) + len(v)
					size += ts + sizeVarintFast(uint64(es)) + es
				}
			}
		case opDoublePackedSlice, opFixed64PackedSlice, opSfixed64PackedSlice:
			s := *(*[]uint64)(fp)
			if len(s) > 0 {
				nb := len(s) * 8
				size += int(f.tagsize) + sizeVarintFast(uint64(nb)) + nb
			}
		case opFloatPackedSlice, opFixed32PackedSlice, opSfixed32PackedSlice:
			s := *(*[]uint32)(fp)
			if len(s) > 0 {
				nb := len(s) * 4
				size += int(f.tagsize) + sizeVarintFast(uint64(nb)) + nb
			}
		case opInt64PackedSlice:
			s := *(*[]int64)(fp)
			if len(s) > 0 {
				nb := 0
				for _, v := range s {
					nb += sizeVarintFast(uint64(v))
				}
				size += int(f.tagsize) + sizeVarintFast(uint64(nb)) + nb
			}
		default:
			cf := f.cf
			if cf.funcs.size == nil {
				continue
			}
			fptr := pointer{p: fp}
			if f.flags&fastFlagIsPointer != 0 && fptr.Elem().IsNil() {
				continue
			}
			size += cf.funcs.size(fptr, cf, opts)
		}
	}
	if mi.unknownOffset.IsValid() {
		if u := mi.getUnknownBytes(p); u != nil {
			size += len(*u)
		}
	}
	if mi.sizecacheOffset.IsValid() {
		var want int32
		if size <= (math.MaxInt32 - 1) {
			want = int32(size + 1)
		}
		scPtr := p.Apply(mi.sizecacheOffset).Int32()
		// Avoid atomic store (MESI Exclusive invalidation) when cached size is unchanged.
		if atomic.LoadInt32(scPtr) != want {
			atomic.StoreInt32(scPtr, want)
		}
	}
	return size
}

// putVarintBackwardSlow encodes multi-byte (>= 128) varints backwards into buf ending at pos.
func putVarintBackwardSlow(buf []byte, pos int, v uint64) int {
	n := sizeVarintFast(v)
	if pos < n {
		return -1
	}
	pos -= n
	base := unsafe.Add(unsafe.Pointer(unsafe.SliceData(buf)), pos)
	i := uintptr(0)
	for v >= 0x80 {
		*(*byte)(unsafe.Add(base, i)) = byte(v) | 0x80
		v >>= 7
		i++
	}
	*(*byte)(unsafe.Add(base, i)) = byte(v)
	return pos
}

const (
	marshalPoolInitCap = 4096
	marshalPoolMaxCap  = 256 * 1024
)

var marshalBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, marshalPoolInitCap)
		return &b
	},
}

// marshalOnePassInto marshals backwards directly into a caller-provided empty
// buffer (len(dst)==0, cap(dst)>0) in a single pass with zero allocations.
func (mi *MessageInfo) marshalOnePassInto(dst []byte, p pointer, opts marshalOptions) ([]byte, error) {
	full := dst[:cap(dst)]
	pos, err := mi.marshalBackward(full, len(full), p, opts)
	if err == nil {
		n := len(full) - pos
		if n == 0 {
			return dst[:0], nil
		}
		if pos > 0 {
			copy(full[:n], full[pos:])
		}
		return full[:n], nil
	}
	if err != errSizeMismatch && err != errFallbackTwoPass {
		return dst[:0], err
	}
	totalSize := mi.sizePointerFast(p, opts)
	if totalSize == 0 {
		return dst[:0], nil
	}
	if err == errSizeMismatch {
		out := make([]byte, totalSize)
		pos, berr := mi.marshalBackward(out, totalSize, p, opts)
		if berr == nil && pos == 0 {
			return out, nil
		}
		if berr != nil && berr != errSizeMismatch && berr != errFallbackTwoPass {
			return dst[:0], berr
		}
	}
	out := make([]byte, 0, totalSize)
	opts.flags |= 1 << 1 // protoiface.MarshalUseCachedSize
	return mi.marshalAppendPointer(out, p, opts)
}

// marshalOnePass performs single-pass backward marshaling into a per-P pooled
// scratch buffer (zero stack memclr, zero Size() pass, zero second map iteration,
// and runtime.makeslicecopy allocates the exact output without zeroing).
func (mi *MessageInfo) marshalOnePass(p pointer, opts marshalOptions) ([]byte, error) {
	bp := marshalBufPool.Get().(*[]byte)
	buf := *bp
	pos, err := mi.marshalBackward(buf, len(buf), p, opts)
	if err == nil {
		src := buf[pos:]
		if len(src) == 0 {
			marshalBufPool.Put(bp)
			return nil, nil
		}
		// Syntactic len(src) triggers Go's runtime.makeslicecopy (allocates without zeroing).
		out := make([]byte, len(src))
		copy(out, src)
		marshalBufPool.Put(bp)
		return out, nil
	}
	if err != errSizeMismatch && err != errFallbackTwoPass {
		marshalBufPool.Put(bp)
		return nil, err
	}
	// Scratch buffer too small (or non-fast child): compute exact size once.
	totalSize := mi.sizePointerFast(p, opts)
	if totalSize == 0 {
		marshalBufPool.Put(bp)
		return nil, nil
	}
	if err == errSizeMismatch {
		// Grow the pooled buffer up to marshalPoolMaxCap so subsequent large
		// messages on this P also execute in a single pass.
		if totalSize <= marshalPoolMaxCap {
			grown := make([]byte, max(totalSize, len(buf)*2))
			*bp = grown
			pos, berr := mi.marshalBackward(grown, len(grown), p, opts)
			if berr == nil {
				src := grown[pos:]
				out := make([]byte, len(src))
				copy(out, src)
				marshalBufPool.Put(bp)
				return out, nil
			}
			marshalBufPool.Put(bp)
			if berr != errSizeMismatch && berr != errFallbackTwoPass {
				return nil, berr
			}
		} else {
			marshalBufPool.Put(bp)
			out := make([]byte, totalSize)
			pos, berr := mi.marshalBackward(out, totalSize, p, opts)
			if berr == nil && pos == 0 {
				return out, nil
			}
			if berr != nil && berr != errSizeMismatch && berr != errFallbackTwoPass {
				return nil, berr
			}
		}
	} else {
		marshalBufPool.Put(bp)
	}
	out := make([]byte, 0, totalSize)
	opts.flags |= 1 << 1 // protoiface.MarshalUseCachedSize
	return mi.marshalAppendPointer(out, p, opts)
}

// marshalBackward fills buf[..pos] backwards from the end of buf.
// Because every length-delimited submessage and map entry is written before its
// length prefix, it never needs to re-read sizecache or recompute nested sizes,
// and never executes append/growslice capacity checks.
func (mi *MessageInfo) marshalBackward(buf []byte, pos int, p pointer, opts marshalOptions) (int, error) {
	if p.IsNil() {
		return pos, nil
	}
	if mi.unknownOffset.IsValid() {
		if u := mi.getUnknownBytes(p); u != nil && len(*u) > 0 {
			ul := len(*u)
			if pos < ul {
				return 0, errSizeMismatch
			}
			pos -= ul
			copy(buf[pos:], *u)
		}
	}

	base := p.p
	ff := mi.fastFields
	var err error
	for i := len(ff) - 1; i >= 0; i-- {
		f := &ff[i]
		fp := unsafe.Add(base, uintptr(f.offset))
		switch f.op {
		case opStringNoZeroUTF8:
			v := *(*string)(fp)
			lv := len(v)
			if lv == 0 {
				continue
			}
			if pos < lv {
				return 0, errSizeMismatch
			}
			pos -= lv
			if !copyAndValidateUTF8String(buf[pos:], v) {
				return 0, errInvalidUTF8{}
			}
			if lv < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(lv)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opStringNoZero:
			v := *(*string)(fp)
			lv := len(v)
			if lv == 0 {
				continue
			}
			if pos < lv {
				return 0, errSizeMismatch
			}
			pos -= lv
			copy(buf[pos:], v)
			if lv < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(lv)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opInt64NoZero, opUint64NoZero:
			v := *(*uint64)(fp)
			if v == 0 {
				continue
			}
			if v < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(v)
			} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
				return 0, errSizeMismatch
			}
		case opInt32NoZero:
			v := uint64(*(*int32)(fp))
			if v == 0 {
				continue
			}
			if v < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(v)
			} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
				return 0, errSizeMismatch
			}
		case opUint32NoZero:
			v := uint64(*(*uint32)(fp))
			if v == 0 {
				continue
			}
			if v < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(v)
			} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
				return 0, errSizeMismatch
			}
		case opBoolNoZero:
			if !*(*bool)(fp) {
				continue
			}
			if pos < 1 {
				return 0, errSizeMismatch
			}
			pos--
			buf[pos] = 1
		case opDoubleNoZero, opFixed64NoZero, opSfixed64NoZero:
			v := *(*uint64)(fp)
			if v == 0 {
				continue
			}
			if pos < 8 {
				return 0, errSizeMismatch
			}
			pos -= 8
			binary.LittleEndian.PutUint64(buf[pos:], v)
		case opFloatNoZero, opFixed32NoZero, opSfixed32NoZero:
			v := *(*uint32)(fp)
			if v == 0 {
				continue
			}
			if pos < 4 {
				return 0, errSizeMismatch
			}
			pos -= 4
			binary.LittleEndian.PutUint32(buf[pos:], v)
		case opSint32NoZero:
			sv := *(*int32)(fp)
			if sv == 0 {
				continue
			}
			v := protowire.EncodeZigZag(int64(sv))
			if v < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(v)
			} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
				return 0, errSizeMismatch
			}
		case opSint64NoZero:
			sv := *(*int64)(fp)
			if sv == 0 {
				continue
			}
			v := protowire.EncodeZigZag(sv)
			if v < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(v)
			} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
				return 0, errSizeMismatch
			}
		case opBytesNoZero:
			v := *(*[]byte)(fp)
			lv := len(v)
			if lv == 0 {
				continue
			}
			if pos < lv {
				return 0, errSizeMismatch
			}
			pos -= lv
			copy(buf[pos:], v)
			if lv < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(lv)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opMessage:
			cp := *(*unsafe.Pointer)(fp)
			if cp == nil {
				continue
			}
			cmi := f.mi
			cmi.init()
			end := pos
			if cmi.canFastBackward {
				pos, err = cmi.marshalBackward(buf, pos, pointer{p: cp}, opts)
				if err != nil {
					return 0, err
				}
			} else {
				return 0, errFallbackTwoPass
			}
			ml := end - pos
			if ml < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(ml)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(ml)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opMessageSlice:
			s := *(*[]pointer)(fp)
			if len(s) == 0 {
				continue
			}
			// Fast bailout when slice clearly exceeds remaining scratch buffer.
			if len(s)*2 > pos {
				return 0, errSizeMismatch
			}
			cmi := f.mi
			cmi.init()
			if !cmi.canFastBackward {
				return 0, errFallbackTwoPass
			}
			wt := f.wiretag
			for j := len(s) - 1; j >= 0; j-- {
				end := pos
				if !s[j].IsNil() {
					pos, err = cmi.marshalBackward(buf, pos, s[j], opts)
					if err != nil {
						return 0, err
					}
				}
				ml := end - pos
				if ml < 0x80 {
					if pos < 1 {
						return 0, errSizeMismatch
					}
					pos--
					buf[pos] = byte(ml)
				} else if pos = putVarintBackwardSlow(buf, pos, uint64(ml)); pos < 0 {
					return 0, errSizeMismatch
				}
				if wt < 0x80 {
					if pos < 1 {
						return 0, errSizeMismatch
					}
					pos--
					buf[pos] = byte(wt)
				} else if pos = putVarintBackwardSlow(buf, pos, uint64(wt)); pos < 0 {
					return 0, errSizeMismatch
				}
			}
			continue
		case opStringSliceUTF8, opStringSlice:
			s := *(*[]string)(fp)
			checkUTF8 := f.op == opStringSliceUTF8
			wt := f.wiretag
			for j := len(s) - 1; j >= 0; j-- {
				v := s[j]
				lv := len(v)
				if pos < lv {
					return 0, errSizeMismatch
				}
				pos -= lv
				if checkUTF8 {
					if !copyAndValidateUTF8String(buf[pos:], v) {
						return 0, errInvalidUTF8{}
					}
				} else {
					copy(buf[pos:], v)
				}
				if lv < 0x80 {
					if pos < 1 {
						return 0, errSizeMismatch
					}
					pos--
					buf[pos] = byte(lv)
				} else if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 0 {
					return 0, errSizeMismatch
				}
				if wt < 0x80 {
					if pos < 1 {
						return 0, errSizeMismatch
					}
					pos--
					buf[pos] = byte(wt)
				} else if pos = putVarintBackwardSlow(buf, pos, uint64(wt)); pos < 0 {
					return 0, errSizeMismatch
				}
			}
			continue
		case opMapStringStringUTF8, opMapStringStringNoUTF8:
			m := *(*map[string]string)(fp)
			if len(m) == 0 {
				continue
			}
			checkUTF8 := f.op == opMapStringStringUTF8
			wt := f.wiretag
			if opts.Deterministic() {
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for j := len(keys) - 1; j >= 0; j-- {
					k := keys[j]
					v := m[k]
					if checkUTF8 && (!validUTF8String(k) || !validUTF8String(v)) {
						return 0, errInvalidUTF8{}
					}
					end := pos
					lv := len(v)
					if pos < lv {
						return 0, errSizeMismatch
					}
					pos -= lv
					copy(buf[pos:], v)
					if lv < 0x80 {
						if pos < 2 {
							return 0, errSizeMismatch
						}
						pos -= 2
						buf[pos] = 0x12
						buf[pos+1] = byte(lv)
					} else {
						if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = 0x12
					}
					lk := len(k)
					if pos < lk {
						return 0, errSizeMismatch
					}
					pos -= lk
					copy(buf[pos:], k)
					if lk < 0x80 {
						if pos < 2 {
							return 0, errSizeMismatch
						}
						pos -= 2
						buf[pos] = 0x0a
						buf[pos+1] = byte(lk)
					} else {
						if pos = putVarintBackwardSlow(buf, pos, uint64(lk)); pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = 0x0a
					}
					el := end - pos
					if el < 0x80 {
						if pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = byte(el)
					} else if pos = putVarintBackwardSlow(buf, pos, uint64(el)); pos < 0 {
						return 0, errSizeMismatch
					}
					if wt < 0x80 {
						if pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = byte(wt)
					} else if pos = putVarintBackwardSlow(buf, pos, uint64(wt)); pos < 0 {
						return 0, errSizeMismatch
					}
				}
			} else {
				for k, v := range m {
					end := pos
					lv := len(v)
					if pos < lv {
						return 0, errSizeMismatch
					}
					pos -= lv
					if checkUTF8 {
						if !copyAndValidateUTF8String(buf[pos:], v) {
							return 0, errInvalidUTF8{}
						}
					} else {
						copy(buf[pos:], v)
					}
					if lv < 0x80 {
						if pos < 2 {
							return 0, errSizeMismatch
						}
						pos -= 2
						buf[pos] = 0x12
						buf[pos+1] = byte(lv)
					} else {
						if pos = putVarintBackwardSlow(buf, pos, uint64(lv)); pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = 0x12
					}
					lk := len(k)
					if pos < lk {
						return 0, errSizeMismatch
					}
					pos -= lk
					if checkUTF8 {
						if !copyAndValidateUTF8String(buf[pos:], k) {
							return 0, errInvalidUTF8{}
						}
					} else {
						copy(buf[pos:], k)
					}
					if lk < 0x80 {
						if pos < 2 {
							return 0, errSizeMismatch
						}
						pos -= 2
						buf[pos] = 0x0a
						buf[pos+1] = byte(lk)
					} else {
						if pos = putVarintBackwardSlow(buf, pos, uint64(lk)); pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = 0x0a
					}
					el := end - pos
					if el < 0x80 {
						if pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = byte(el)
					} else if pos = putVarintBackwardSlow(buf, pos, uint64(el)); pos < 0 {
						return 0, errSizeMismatch
					}
					if wt < 0x80 {
						if pos < 1 {
							return 0, errSizeMismatch
						}
						pos--
						buf[pos] = byte(wt)
					} else if pos = putVarintBackwardSlow(buf, pos, uint64(wt)); pos < 0 {
						return 0, errSizeMismatch
					}
				}
			}
			continue
		case opDoublePackedSlice, opFixed64PackedSlice, opSfixed64PackedSlice:
			s := *(*[]uint64)(fp)
			if len(s) == 0 {
				continue
			}
			nb := len(s) * 8
			if pos < nb {
				return 0, errSizeMismatch
			}
			pos -= nb
			if isLittleEndian {
				src := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), nb)
				copy(buf[pos:], src)
			} else {
				for j, v := range s {
					binary.LittleEndian.PutUint64(buf[pos+j*8:], v)
				}
			}
			if nb < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(nb)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(nb)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opFloatPackedSlice, opFixed32PackedSlice, opSfixed32PackedSlice:
			s := *(*[]uint32)(fp)
			if len(s) == 0 {
				continue
			}
			nb := len(s) * 4
			if pos < nb {
				return 0, errSizeMismatch
			}
			pos -= nb
			if isLittleEndian {
				src := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(s))), nb)
				copy(buf[pos:], src)
			} else {
				for j, v := range s {
					binary.LittleEndian.PutUint32(buf[pos+j*4:], v)
				}
			}
			if nb < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(nb)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(nb)); pos < 0 {
				return 0, errSizeMismatch
			}
		case opInt64PackedSlice:
			s := *(*[]int64)(fp)
			if len(s) == 0 {
				continue
			}
			if len(s) > pos {
				return 0, errSizeMismatch
			}
			end := pos
			for j := len(s) - 1; j >= 0; j-- {
				v := uint64(s[j])
				if v < 0x80 {
					if pos < 1 {
						return 0, errSizeMismatch
					}
					pos--
					buf[pos] = byte(v)
				} else if pos = putVarintBackwardSlow(buf, pos, v); pos < 0 {
					return 0, errSizeMismatch
				}
			}
			nb := end - pos
			if nb < 0x80 {
				if pos < 1 {
					return 0, errSizeMismatch
				}
				pos--
				buf[pos] = byte(nb)
			} else if pos = putVarintBackwardSlow(buf, pos, uint64(nb)); pos < 0 {
				return 0, errSizeMismatch
			}
		default:
			continue
		}
		// Shared tag emission for all non-repeated singular/message fields.
		wt := f.wiretag
		if wt < 0x80 {
			if pos < 1 {
				return 0, errSizeMismatch
			}
			pos--
			buf[pos] = byte(wt)
		} else if pos = putVarintBackwardSlow(buf, pos, uint64(wt)); pos < 0 {
			return 0, errSizeMismatch
		}
	}
	return pos, nil
}

// unmarshalPointerFast is a compact table-driven opcode VM for eager unmarshaling.
// It keeps all common scalar, string, message, repeated-message, and map<string,string>
// decoding inline inside a single L1i-resident loop with zero indirect function calls.
func (mi *MessageInfo) unmarshalPointerFast(b []byte, p pointer, groupTag protowire.Number, opts unmarshalOptions, slab *stringSlab) (out unmarshalOutput, err error) {
	initialized := true
	var requiredMask uint64
	var exts *map[int32]ExtensionField

	base := p.p
	ff := mi.fastFields
	ffLen := len(ff)
	fi := 0
	dense := mi.denseFast
	denseLen := uint64(len(dense))
	alias := opts.AliasStringsAndBytes()
	aliasStrings := alias || slab == nil
	start := len(b)

	for len(b) > 0 {
		var f *fastField
		var num protowire.Number
		var wtyp protowire.Type
		var num64 uint64

		// Field-order prediction: protobuf encoders emit fields in ascending field-number
		// order, so checking the expected 1-byte tag skips shifting, range checks,
		// EndGroup checks, and dense-table indexing on ~95%+ of fields.
		b0 := b[0]
		if b0 < 0x80 && fi < ffLen {
			cand := &ff[fi]
			if cand.wiretag == uint32(b0) && cand.op != opFallback {
				b = b[1:]
				f = cand
				wtyp = protowire.Type(b0 & 7)
				fi++
				goto dispatchFast
			}
			if fi+1 < ffLen {
				cand2 := &ff[fi+1]
				if cand2.wiretag == uint32(b0) && cand2.op != opFallback {
					b = b[1:]
					f = cand2
					wtyp = protowire.Type(b0 & 7)
					fi += 2
					goto dispatchFast
				}
			}
		}

		{
			// General tag parse (out-of-order, skipped >1 field, >15 field number, or wrong wire type).
			var tag uint64
			if b0 < 0x80 {
				tag = uint64(b0)
				b = b[1:]
			} else if len(b) >= 2 && b[1] < 0x80 {
				tag = uint64(b0&0x7f) | uint64(b[1])<<7
				b = b[2:]
			} else {
				var n int
				tag, n = protowire.ConsumeVarint(b)
				if n < 0 {
					return out, errDecode
				}
				b = b[n:]
			}
			num64 = tag >> 3
			if num64 < uint64(protowire.MinValidNumber) || num64 > uint64(protowire.MaxValidNumber) {
				return out, errDecode
			}
			num = protowire.Number(num64)
			wtyp = protowire.Type(tag & 7)

			if wtyp == protowire.EndGroupType {
				if num != groupTag {
					return out, errDecode
				}
				groupTag = 0
				break
			}

			if num64 < denseLen {
				f = &dense[num64]
				if f.op != opFallback {
					goto dispatchFast
				}
			}
			goto dispatchFallback
		}

	dispatchFast:
		{
			fp := unsafe.Add(base, uintptr(f.offset))
			switch f.op {
			case opStringNoZeroUTF8, opStringNoZero:
				if wtyp != protowire.BytesType {
					goto handleUnknown
				}
				var slen uint64
				var sn int
				if len(b) >= 1 && b[0] < 0x80 {
					slen = uint64(b[0])
					sn = 1
				} else {
					slen, sn = protowire.ConsumeVarint(b)
					if sn < 0 {
						return out, errDecode
					}
				}
				if slen > uint64(len(b)-sn) {
					return out, errDecode
				}
				sb := b[sn : sn+int(slen)]
				if aliasStrings {
					if f.op == opStringNoZeroUTF8 && !validUTF8Bytes(sb) {
						return out, errInvalidUTF8{}
					}
					*(*string)(fp) = strs.UnsafeString(sb)
				} else if f.op == opStringNoZeroUTF8 {
					s, ok := slab.allocUTF8String(sb)
					if !ok {
						return out, errInvalidUTF8{}
					}
					*(*string)(fp) = s
				} else {
					*(*string)(fp) = slab.allocString(sb)
				}
				b = b[sn+int(slen):]
				continue

				case opInt64NoZero, opUint64NoZero, opInt32NoZero, opUint32NoZero, opBoolNoZero, opSint32NoZero, opSint64NoZero:
					if wtyp != protowire.VarintType {
						goto handleUnknown
					}
					var v uint64
					var vn int
					if len(b) >= 1 && b[0] < 0x80 {
						v = uint64(b[0])
						vn = 1
					} else if len(b) >= 2 && b[1] < 0x80 {
						v = uint64(b[0]&0x7f) | uint64(b[1])<<7
						vn = 2
					} else {
						var shift uint
						for vn = 0; vn < len(b); vn++ {
							c := b[vn]
							if shift >= 64 || (shift == 63 && c > 1) {
								return out, errDecode
							}
							v |= uint64(c&0x7f) << shift
							if c < 0x80 {
								vn++
								goto varintDone
							}
							shift += 7
						}
						return out, errDecode
					}
				varintDone:
					switch f.op {
					case opInt64NoZero:
						*(*int64)(fp) = int64(v)
					case opUint64NoZero:
						*(*uint64)(fp) = v
					case opInt32NoZero:
						*(*int32)(fp) = int32(v)
					case opUint32NoZero:
						*(*uint32)(fp) = uint32(v)
					case opBoolNoZero:
						*(*bool)(fp) = v != 0
					case opSint32NoZero:
						*(*int32)(fp) = int32(protowire.DecodeZigZag(v))
					case opSint64NoZero:
						*(*int64)(fp) = protowire.DecodeZigZag(v)
					}
					b = b[vn:]
					continue

				case opDoubleNoZero, opFixed64NoZero, opSfixed64NoZero:
					if wtyp != protowire.Fixed64Type {
						goto handleUnknown
					}
					if len(b) < 8 {
						return out, errDecode
					}
					v := binary.LittleEndian.Uint64(b)
					*(*uint64)(fp) = v
					b = b[8:]
					continue

				case opFloatNoZero, opFixed32NoZero, opSfixed32NoZero:
					if wtyp != protowire.Fixed32Type {
						goto handleUnknown
					}
					if len(b) < 4 {
						return out, errDecode
					}
					v := binary.LittleEndian.Uint32(b)
					*(*uint32)(fp) = v
					b = b[4:]
					continue

				case opBytesNoZero:
					if wtyp != protowire.BytesType {
						goto handleUnknown
					}
					var slen uint64
					var sn int
					if len(b) >= 1 && b[0] < 0x80 {
						slen = uint64(b[0])
						sn = 1
					} else {
						slen, sn = protowire.ConsumeVarint(b)
						if sn < 0 {
							return out, errDecode
						}
					}
					if slen > uint64(len(b)-sn) {
						return out, errDecode
					}
					sb := b[sn : sn+int(slen)]
					if alias {
						*(*[]byte)(fp) = sb
					} else {
						*(*[]byte)(fp) = append(emptyBuf[:], sb...)
					}
					b = b[sn+int(slen):]
					continue

				case opMessage:
					if wtyp != protowire.BytesType {
						goto handleUnknown
					}
					var slen uint64
					var sn int
					if len(b) >= 1 && b[0] < 0x80 {
						slen = uint64(b[0])
						sn = 1
					} else {
						slen, sn = protowire.ConsumeVarint(b)
						if sn < 0 {
							return out, errDecode
						}
					}
					if slen > uint64(len(b)-sn) {
						return out, errDecode
					}
					cmi := f.mi
					fptr := pointer{p: fp}
					child := fptr.Elem()
					if child.IsNil() {
						cmi.init()
						child = pointerOfValue(reflect.New(cmi.elemType))
						fptr.SetPointer(child)
					} else {
						cmi.init()
					}
					var o unmarshalOutput
					var merr error
					if cmi.canFastVM {
						if opts.depth <= 0 {
							return out, errRecursionDepth
						}
						childOpts := opts
						childOpts.depth--
						o, merr = cmi.unmarshalPointerFast(b[sn:sn+int(slen)], child, 0, childOpts, slab)
					} else {
						o, merr = cmi.unmarshalPointer(b[sn:sn+int(slen)], child, 0, opts)
					}
					if merr != nil {
						return out, merr
					}
					if mi.numRequiredFields > 0 {
						requiredMask |= f.cf.validation.requiredBit
					}
					if f.flags&fastFlagHasInitCheck != 0 && !o.initialized {
						initialized = false
					}
					b = b[sn+int(slen):]
					continue

				case opMessageSlice:
					if wtyp != protowire.BytesType {
						goto handleUnknown
					}
					cmi := f.mi
					cmi.init()
					sp := (*[]pointer)(fp)
					count := 1
					if f.wiretag < 0x80 {
						count = countConsecutiveLenDelim(b, byte(f.wiretag))
					}
					if count > 1 {
						*sp = slices.Grow(*sp, count)
					}
					rem := count
					for rem > 0 {
						var batchBase pointer
						batchN := 1
						if rem > 1 && cmi.elemSize > 0 {
							batchN = rem
							if batchN > 32 {
								batchN = 32
							}
							batchBase = pointerOfValue(reflect.MakeSlice(cmi.elemSliceType, batchN, batchN))
						}
						for k := 0; k < batchN; k++ {
							if rem < count {
								b = b[1:] // skip consecutive matching 1-byte tag
							}
							var slen uint64
							var sn int
							if len(b) >= 1 && b[0] < 0x80 {
								slen = uint64(b[0])
								sn = 1
							} else {
								slen, sn = protowire.ConsumeVarint(b)
								if sn < 0 {
									return out, errDecode
								}
							}
							if slen > uint64(len(b)-sn) {
								return out, errDecode
							}
							var child pointer
							if batchN > 1 {
								child = pointer{p: unsafe.Add(batchBase.p, uintptr(k)*cmi.elemSize)}
							} else {
								child = pointerOfValue(reflect.New(cmi.elemType))
							}
							var o unmarshalOutput
							var merr error
							if cmi.canFastVM {
								if opts.depth <= 0 {
									return out, errRecursionDepth
								}
								childOpts := opts
								childOpts.depth--
								o, merr = cmi.unmarshalPointerFast(b[sn:sn+int(slen)], child, 0, childOpts, slab)
							} else {
								o, merr = cmi.unmarshalPointer(b[sn:sn+int(slen)], child, 0, opts)
							}
							if merr != nil {
								return out, merr
							}
							if f.flags&fastFlagHasInitCheck != 0 && !o.initialized {
								initialized = false
							}
							*sp = append(*sp, child)
							b = b[sn+int(slen):]
							rem--
						}
					}
					continue

				case opStringSliceUTF8, opStringSlice:
					if wtyp != protowire.BytesType {
						goto handleUnknown
					}
					sp := (*[]string)(fp)
					checkUTF8 := f.op == opStringSliceUTF8
					count := 1
					if f.wiretag < 0x80 {
						count = countConsecutiveLenDelim(b, byte(f.wiretag))
					}
					if count > 1 {
						*sp = slices.Grow(*sp, count)
					}
					for k := 0; k < count; k++ {
						if k > 0 {
							b = b[1:] // skip consecutive matching 1-byte tag
						}
						var slen uint64
						var sn int
						if len(b) >= 1 && b[0] < 0x80 {
							slen = uint64(b[0])
							sn = 1
						} else {
							slen, sn = protowire.ConsumeVarint(b)
							if sn < 0 {
								return out, errDecode
							}
						}
						if slen > uint64(len(b)-sn) {
							return out, errDecode
						}
						sb := b[sn : sn+int(slen)]
						if aliasStrings {
							if checkUTF8 && !validUTF8Bytes(sb) {
								return out, errInvalidUTF8{}
							}
							*sp = append(*sp, strs.UnsafeString(sb))
						} else if checkUTF8 {
							s, ok := slab.allocUTF8String(sb)
							if !ok {
								return out, errInvalidUTF8{}
							}
							*sp = append(*sp, s)
						} else {
							*sp = append(*sp, slab.allocString(sb))
						}
						b = b[sn+int(slen):]
					}
					continue

				case opMapStringStringUTF8, opMapStringStringNoUTF8:
					mp := (*map[string]string)(fp)
					if opts.depth <= 0 {
						if *mp == nil {
							*mp = make(map[string]string)
						}
						return out, errRecursionDepth
					}
					if wtyp != protowire.BytesType {
						if *mp == nil {
							*mp = make(map[string]string)
						}
						goto handleUnknown
					}
					count := 1
					if f.wiretag < 0x80 {
						count = countConsecutiveLenDelim(b, byte(f.wiretag))
					}
					if *mp == nil {
						if count <= 8 {
							*mp = make(map[string]string)
						} else {
							*mp = make(map[string]string, count)
						}
					}
					m := *mp
					checkUTF8 := f.op == opMapStringStringUTF8
					for k := 0; k < count; k++ {
						if k > 0 {
							b = b[1:] // skip consecutive matching 1-byte tag
						}
						var entryLen uint64
						var en int
						if len(b) >= 1 && b[0] < 0x80 {
							entryLen = uint64(b[0])
							en = 1
						} else {
							entryLen, en = protowire.ConsumeVarint(b)
							if en < 0 {
								return out, errDecode
							}
						}
						if entryLen > uint64(len(b)-en) {
							return out, errDecode
						}
						totalN := en + int(entryLen)
						eb := b[en:totalN]
						var key, val string
						for len(eb) > 0 {
							etag := eb[0]
							if etag == 0x0a {
								eb = eb[1:]
								var slen uint64
								var sn int
								if len(eb) >= 1 && eb[0] < 0x80 {
									slen = uint64(eb[0])
									sn = 1
								} else {
									slen, sn = protowire.ConsumeVarint(eb)
									if sn < 0 {
										return out, errDecode
									}
								}
								if slen > uint64(len(eb)-sn) {
									return out, errDecode
								}
								sb := eb[sn : sn+int(slen)]
								if aliasStrings {
									if checkUTF8 && !validUTF8Bytes(sb) {
										return out, errInvalidUTF8{}
									}
									key = strs.UnsafeString(sb)
								} else if checkUTF8 {
									var ok bool
									key, ok = slab.allocUTF8String(sb)
									if !ok {
										return out, errInvalidUTF8{}
									}
								} else {
									key = slab.allocString(sb)
								}
								eb = eb[sn+int(slen):]
								continue
							}
							if etag == 0x12 {
								eb = eb[1:]
								var slen uint64
								var sn int
								if len(eb) >= 1 && eb[0] < 0x80 {
									slen = uint64(eb[0])
									sn = 1
								} else {
									slen, sn = protowire.ConsumeVarint(eb)
									if sn < 0 {
										return out, errDecode
									}
								}
								if slen > uint64(len(eb)-sn) {
									return out, errDecode
								}
								sb := eb[sn : sn+int(slen)]
								if aliasStrings {
									if checkUTF8 && !validUTF8Bytes(sb) {
										return out, errInvalidUTF8{}
									}
									val = strs.UnsafeString(sb)
								} else if checkUTF8 {
									var ok bool
									val, ok = slab.allocUTF8String(sb)
									if !ok {
										return out, errInvalidUTF8{}
									}
								} else {
									val = slab.allocString(sb)
								}
								eb = eb[sn+int(slen):]
								continue
							}
							enum, ewt, etn := protowire.ConsumeTag(eb)
							if etn < 0 || enum > protowire.MaxValidNumber {
								return out, errDecode
							}
							eb = eb[etn:]
							switch {
							case enum == genid.MapEntry_Key_field_number && ewt == protowire.BytesType:
								sb, sn := protowire.ConsumeBytes(eb)
								if sn < 0 {
									return out, errDecode
								}
								if aliasStrings {
									if checkUTF8 && !validUTF8Bytes(sb) {
										return out, errInvalidUTF8{}
									}
									key = strs.UnsafeString(sb)
								} else if checkUTF8 {
									var ok bool
									key, ok = slab.allocUTF8String(sb)
									if !ok {
										return out, errInvalidUTF8{}
									}
								} else {
									key = slab.allocString(sb)
								}
								eb = eb[sn:]
							case enum == genid.MapEntry_Value_field_number && ewt == protowire.BytesType:
								sb, sn := protowire.ConsumeBytes(eb)
								if sn < 0 {
									return out, errDecode
								}
								if aliasStrings {
									if checkUTF8 && !validUTF8Bytes(sb) {
										return out, errInvalidUTF8{}
									}
									val = strs.UnsafeString(sb)
								} else if checkUTF8 {
									var ok bool
									val, ok = slab.allocUTF8String(sb)
									if !ok {
										return out, errInvalidUTF8{}
									}
								} else {
									val = slab.allocString(sb)
								}
								eb = eb[sn:]
							default:
								sn := protowire.ConsumeFieldValue(enum, ewt, eb)
								if sn < 0 {
									return out, errDecode
								}
								eb = eb[sn:]
							}
						}
						m[key] = val
						b = b[totalN:]
					}
					continue

				case opDoublePackedSlice, opFixed64PackedSlice, opSfixed64PackedSlice:
					sp := (*[]uint64)(fp)
					if wtyp == protowire.BytesType {
						vb, vn := protowire.ConsumeBytes(b)
						if vn < 0 || len(vb)&7 != 0 {
							return out, errDecode
						}
						cnt := len(vb) >> 3
						if cnt > 0 {
							oldLen := len(*sp)
							*sp = slices.Grow(*sp, cnt)[:oldLen+cnt]
							if isLittleEndian {
								dst := unsafe.Slice((*byte)(unsafe.Pointer(&(*sp)[oldLen])), len(vb))
								copy(dst, vb)
							} else {
								s := (*sp)[oldLen:]
								for j := 0; j < cnt; j++ {
									s[j] = binary.LittleEndian.Uint64(vb[j*8:])
								}
							}
						}
						b = b[vn:]
						continue
					}
					if wtyp != protowire.Fixed64Type {
						goto handleUnknown
					}
					if len(b) < 8 {
						return out, errDecode
					}
					*sp = append(*sp, binary.LittleEndian.Uint64(b))
					b = b[8:]
					continue

				case opFloatPackedSlice, opFixed32PackedSlice, opSfixed32PackedSlice:
					sp := (*[]uint32)(fp)
					if wtyp == protowire.BytesType {
						vb, vn := protowire.ConsumeBytes(b)
						if vn < 0 || len(vb)&3 != 0 {
							return out, errDecode
						}
						cnt := len(vb) >> 2
						if cnt > 0 {
							oldLen := len(*sp)
							*sp = slices.Grow(*sp, cnt)[:oldLen+cnt]
							if isLittleEndian {
								dst := unsafe.Slice((*byte)(unsafe.Pointer(&(*sp)[oldLen])), len(vb))
								copy(dst, vb)
							} else {
								s := (*sp)[oldLen:]
								for j := 0; j < cnt; j++ {
									s[j] = binary.LittleEndian.Uint32(vb[j*4:])
								}
							}
						}
						b = b[vn:]
						continue
					}
					if wtyp != protowire.Fixed32Type {
						goto handleUnknown
					}
					if len(b) < 4 {
						return out, errDecode
					}
					*sp = append(*sp, binary.LittleEndian.Uint32(b))
					b = b[4:]
					continue

				case opInt64PackedSlice:
					sp := (*[]int64)(fp)
					if wtyp == protowire.BytesType {
						vb, vn := protowire.ConsumeBytes(b)
						if vn < 0 {
							return out, errDecode
						}
						cnt := 0
						for _, c := range vb {
							if c < 0x80 {
								cnt++
							}
						}
						if cnt > 0 {
							*sp = slices.Grow(*sp, cnt)
						}
						s := *sp
						for len(vb) > 0 {
							var v uint64
							var n int
							if vb[0] < 0x80 {
								v = uint64(vb[0])
								n = 1
							} else if len(vb) >= 2 && vb[1] < 0x80 {
								v = uint64(vb[0]&0x7f) | uint64(vb[1])<<7
								n = 2
							} else {
								v, n = protowire.ConsumeVarint(vb)
								if n < 0 {
									return out, errDecode
								}
							}
							s = append(s, int64(v))
							vb = vb[n:]
						}
						*sp = s
						b = b[vn:]
						continue
					}
					if wtyp != protowire.VarintType {
						goto handleUnknown
					}
					v, vn := protowire.ConsumeVarint(b)
					if vn < 0 {
						return out, errDecode
					}
					*sp = append(*sp, int64(v))
					b = b[vn:]
					continue
			}
		}

	dispatchFallback:
		{
			// Fallback path for opFallback fields, sparse field numbers, and extensions.
			var cf *coderFieldInfo
			if num64 < denseLen {
				cf = dense[num64].cf
			} else {
				cf = mi.coderFields[num]
			}
			var n int
			err := errUnknown
			switch {
			case cf != nil:
				if cf.funcs.unmarshal == nil {
					break
				}
				var o unmarshalOutput
				o, err = cf.funcs.unmarshal(b, p.Apply(cf.offset), wtyp, cf, opts)
				n = o.n
				if err != nil {
					break
				}
				requiredMask |= cf.validation.requiredBit
				if cf.funcs.isInit != nil && !o.initialized {
					initialized = false
				}
			default:
				if exts == nil && mi.extensionOffset.IsValid() {
					exts = p.Apply(mi.extensionOffset).Extensions()
					if *exts == nil {
						*exts = make(map[int32]ExtensionField)
					}
				}
				if exts == nil {
					break
				}
				var o unmarshalOutput
				o, err = mi.unmarshalExtension(b, num, wtyp, *exts, opts)
				if err != nil {
					break
				}
				n = o.n
				if !o.initialized {
					initialized = false
				}
			}
			if err != nil {
				if err != errUnknown {
					return out, err
				}
				goto handleUnknown
			}
			b = b[n:]
			continue
		}

	handleUnknown:
		n := protowire.ConsumeFieldValue(num, wtyp, b)
		if n < 0 {
			return out, errDecode
		}
		if !opts.DiscardUnknown() && mi.unknownOffset.IsValid() {
			u := mi.mutableUnknownBytes(p)
			*u = protowire.AppendTag(*u, num, wtyp)
			*u = append(*u, b[:n]...)
		}
		b = b[n:]
	}

	if groupTag != 0 {
		return out, errDecode
	}
	if mi.numRequiredFields > 0 && bits.OnesCount64(requiredMask) != int(mi.numRequiredFields) {
		initialized = false
	}
	if initialized {
		out.initialized = true
	}
	out.n = start - len(b)
	return out, nil
}
