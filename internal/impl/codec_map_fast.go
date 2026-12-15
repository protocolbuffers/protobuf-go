// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"cmp"
	"encoding/binary"
	"math"
	"reflect"
	"slices"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/internal/genid"
	"google.golang.org/protobuf/internal/strs"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var (
	typeMapStringString  = reflect.TypeFor[map[string]string]()
	typeMapStringInt64   = reflect.TypeFor[map[string]int64]()
	typeMapStringInt32   = reflect.TypeFor[map[string]int32]()
	typeMapStringUint64  = reflect.TypeFor[map[string]uint64]()
	typeMapStringUint32  = reflect.TypeFor[map[string]uint32]()
	typeMapStringBool    = reflect.TypeFor[map[string]bool]()
	typeMapStringFloat64 = reflect.TypeFor[map[string]float64]()
	typeMapStringFloat32 = reflect.TypeFor[map[string]float32]()
	typeMapStringBytes   = reflect.TypeFor[map[string][]byte]()
	typeMapInt64String   = reflect.TypeFor[map[int64]string]()
	typeMapInt32String   = reflect.TypeFor[map[int32]string]()
	typeMapUint64String  = reflect.TypeFor[map[uint64]string]()
	typeMapUint32String  = reflect.TypeFor[map[uint32]string]()
	typeMapInt64Int64    = reflect.TypeFor[map[int64]int64]()
	typeMapInt32Int32    = reflect.TypeFor[map[int32]int32]()
)

// fastMapCoder returns specialized, zero-reflection, zero-allocation pointerCoderFuncs
// for common concrete Go map types. Returns ok=false for uncommon map types so callers
// fall back to the generic reflection map coder.
func fastMapCoder(fd protoreflect.FieldDescriptor, ft reflect.Type) (funcs pointerCoderFuncs, ok bool) {
	keyField := fd.MapKey()
	valField := fd.MapValue()
	kk := keyField.Kind()
	vk := valField.Kind()

	switch ft {
	case typeMapStringString:
		if kk == protoreflect.StringKind && vk == protoreflect.StringKind {
			keyUTF8 := strs.EnforceUTF8(keyField)
			valUTF8 := strs.EnforceUTF8(valField)
			if keyUTF8 && valUTF8 {
				return coderMapStringStringUTF8, true
			}
			if !keyUTF8 && !valUTF8 {
				return coderMapStringStringNoUTF8, true
			}
		}
	case typeMapStringInt64:
		if kk == protoreflect.StringKind && (vk == protoreflect.Int64Kind || vk == protoreflect.Sint64Kind || vk == protoreflect.Sfixed64Kind) {
			return makeScalarMapCoder[string, int64](keyField, valField), true
		}
	case typeMapStringInt32:
		if kk == protoreflect.StringKind && (vk == protoreflect.Int32Kind || vk == protoreflect.Sint32Kind || vk == protoreflect.Sfixed32Kind) {
			return makeScalarMapCoder[string, int32](keyField, valField), true
		}
	case typeMapStringUint64:
		if kk == protoreflect.StringKind && (vk == protoreflect.Uint64Kind || vk == protoreflect.Fixed64Kind) {
			return makeScalarMapCoder[string, uint64](keyField, valField), true
		}
	case typeMapStringUint32:
		if kk == protoreflect.StringKind && (vk == protoreflect.Uint32Kind || vk == protoreflect.Fixed32Kind) {
			return makeScalarMapCoder[string, uint32](keyField, valField), true
		}
	case typeMapStringBool:
		if kk == protoreflect.StringKind && vk == protoreflect.BoolKind {
			return makeScalarMapCoder[string, bool](keyField, valField), true
		}
	case typeMapStringFloat64:
		if kk == protoreflect.StringKind && vk == protoreflect.DoubleKind {
			return makeScalarMapCoder[string, float64](keyField, valField), true
		}
	case typeMapStringFloat32:
		if kk == protoreflect.StringKind && vk == protoreflect.FloatKind {
			return makeScalarMapCoder[string, float32](keyField, valField), true
		}
	case typeMapStringBytes:
		if kk == protoreflect.StringKind && vk == protoreflect.BytesKind {
			return makeScalarMapCoder[string, []byte](keyField, valField), true
		}
	case typeMapInt64String:
		if (kk == protoreflect.Int64Kind || kk == protoreflect.Sint64Kind || kk == protoreflect.Sfixed64Kind) && vk == protoreflect.StringKind {
			return makeScalarMapCoder[int64, string](keyField, valField), true
		}
	case typeMapInt32String:
		if (kk == protoreflect.Int32Kind || kk == protoreflect.Sint32Kind || kk == protoreflect.Sfixed32Kind) && vk == protoreflect.StringKind {
			return makeScalarMapCoder[int32, string](keyField, valField), true
		}
	case typeMapUint64String:
		if (kk == protoreflect.Uint64Kind || kk == protoreflect.Fixed64Kind) && vk == protoreflect.StringKind {
			return makeScalarMapCoder[uint64, string](keyField, valField), true
		}
	case typeMapUint32String:
		if (kk == protoreflect.Uint32Kind || kk == protoreflect.Fixed32Kind) && vk == protoreflect.StringKind {
			return makeScalarMapCoder[uint32, string](keyField, valField), true
		}
	case typeMapInt64Int64:
		if (kk == protoreflect.Int64Kind || kk == protoreflect.Sint64Kind || kk == protoreflect.Sfixed64Kind) &&
			(vk == protoreflect.Int64Kind || vk == protoreflect.Sint64Kind || vk == protoreflect.Sfixed64Kind) {
			return makeScalarMapCoder[int64, int64](keyField, valField), true
		}
	case typeMapInt32Int32:
		if (kk == protoreflect.Int32Kind || kk == protoreflect.Sint32Kind || kk == protoreflect.Sfixed32Kind) &&
			(vk == protoreflect.Int32Kind || vk == protoreflect.Sint32Kind || vk == protoreflect.Sfixed32Kind) {
			return makeScalarMapCoder[int32, int32](keyField, valField), true
		}
	}
	return pointerCoderFuncs{}, false
}

// --- Specialized map[string]string fast path (the single most common protobuf map type) ---

var coderMapStringStringUTF8 = pointerCoderFuncs{
	size:      sizeMapStringString,
	marshal:   appendMapStringStringUTF8,
	unmarshal: consumeMapStringStringUTF8,
	merge:     mergeMapStringString,
}

var coderMapStringStringNoUTF8 = pointerCoderFuncs{
	size:      sizeMapStringString,
	marshal:   appendMapStringStringNoUTF8,
	unmarshal: consumeMapStringStringNoUTF8,
	merge:     mergeMapStringString,
}

func sizeMapStringString(p pointer, f *coderFieldInfo, opts marshalOptions) int {
	m := *(*map[string]string)(p.p)
	if len(m) == 0 {
		return 0
	}
	n := 0
	tagsize := f.tagsize
	for k, v := range m {
		entrySize := 1 + protowire.SizeBytes(len(k)) + 1 + protowire.SizeBytes(len(v))
		n += tagsize + protowire.SizeBytes(entrySize)
	}
	return n
}

func appendMapStringStringUTF8(b []byte, p pointer, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
	return appendMapStringString(b, p, f, opts, true)
}

func appendMapStringStringNoUTF8(b []byte, p pointer, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
	return appendMapStringString(b, p, f, opts, false)
}

func appendMapStringString(b []byte, p pointer, f *coderFieldInfo, opts marshalOptions, checkUTF8 bool) ([]byte, error) {
	m := *(*map[string]string)(p.p)
	if len(m) == 0 {
		return b, nil
	}
	wiretag := f.wiretag
	if opts.Deterministic() {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			v := m[k]
			if checkUTF8 && (!utf8.ValidString(k) || !utf8.ValidString(v)) {
				return b, errInvalidUTF8{}
			}
			entrySize := 1 + protowire.SizeBytes(len(k)) + 1 + protowire.SizeBytes(len(v))
			b = protowire.AppendVarint(b, wiretag)
			b = protowire.AppendVarint(b, uint64(entrySize))
			b = append(b, 0x0a)
			b = protowire.AppendString(b, k)
			b = append(b, 0x12)
			b = protowire.AppendString(b, v)
		}
		return b, nil
	}
	for k, v := range m {
		if checkUTF8 && (!utf8.ValidString(k) || !utf8.ValidString(v)) {
			return b, errInvalidUTF8{}
		}
		entrySize := 1 + protowire.SizeBytes(len(k)) + 1 + protowire.SizeBytes(len(v))
		b = protowire.AppendVarint(b, wiretag)
		b = protowire.AppendVarint(b, uint64(entrySize))
		b = append(b, 0x0a)
		b = protowire.AppendString(b, k)
		b = append(b, 0x12)
		b = protowire.AppendString(b, v)
	}
	return b, nil
}

func consumeMapStringStringUTF8(b []byte, p pointer, wtyp protowire.Type, f *coderFieldInfo, opts unmarshalOptions) (unmarshalOutput, error) {
	return consumeMapStringString(b, p, wtyp, opts, true)
}

func consumeMapStringStringNoUTF8(b []byte, p pointer, wtyp protowire.Type, f *coderFieldInfo, opts unmarshalOptions) (unmarshalOutput, error) {
	return consumeMapStringString(b, p, wtyp, opts, false)
}

func consumeMapStringString(b []byte, p pointer, wtyp protowire.Type, opts unmarshalOptions, checkUTF8 bool) (out unmarshalOutput, err error) {
	mp := (*map[string]string)(p.p)
	if *mp == nil {
		*mp = make(map[string]string)
	}
	if opts.depth--; opts.depth < 0 {
		return out, errRecursionDepth
	}
	if wtyp != protowire.BytesType {
		return out, errUnknown
	}
	// Inline ConsumeBytes fast path for entry length.
	var entryLen uint64
	var tagN int
	if len(b) >= 1 && b[0] < 0x80 {
		entryLen = uint64(b[0])
		tagN = 1
	} else {
		entryLen, tagN = protowire.ConsumeVarint(b)
		if tagN < 0 {
			return out, errDecode
		}
	}
	if entryLen > uint64(len(b)-tagN) {
		return out, errDecode
	}
	totalN := tagN + int(entryLen)
	eb := b[tagN:totalN]

	var key, val string
	alias := opts.AliasStringsAndBytes()
	for len(eb) > 0 {
		tag := eb[0]
		if tag == 0x0a { // field 1, BytesType (key)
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
			if checkUTF8 && !utf8.Valid(sb) {
				return out, errInvalidUTF8{}
			}
			if alias {
				key = strs.UnsafeString(sb)
			} else {
				key = string(sb)
			}
			eb = eb[sn+int(slen):]
			continue
		}
		if tag == 0x12 { // field 2, BytesType (val)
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
			if checkUTF8 && !utf8.Valid(sb) {
				return out, errInvalidUTF8{}
			}
			if alias {
				val = strs.UnsafeString(sb)
			} else {
				val = string(sb)
			}
			eb = eb[sn+int(slen):]
			continue
		}
		// General fallback for non-canonical tags, wrong wire type, or unknown fields inside map entry.
		num, wt, tn := protowire.ConsumeTag(eb)
		if tn < 0 || num > protowire.MaxValidNumber {
			return out, errDecode
		}
		eb = eb[tn:]
		switch {
		case num == genid.MapEntry_Key_field_number && wt == protowire.BytesType:
			sb, sn := protowire.ConsumeBytes(eb)
			if sn < 0 {
				return out, errDecode
			}
			if checkUTF8 && !utf8.Valid(sb) {
				return out, errInvalidUTF8{}
			}
			if alias {
				key = strs.UnsafeString(sb)
			} else {
				key = string(sb)
			}
			eb = eb[sn:]
		case num == genid.MapEntry_Value_field_number && wt == protowire.BytesType:
			sb, sn := protowire.ConsumeBytes(eb)
			if sn < 0 {
				return out, errDecode
			}
			if checkUTF8 && !utf8.Valid(sb) {
				return out, errInvalidUTF8{}
			}
			if alias {
				val = strs.UnsafeString(sb)
			} else {
				val = string(sb)
			}
			eb = eb[sn:]
		default:
			sn := protowire.ConsumeFieldValue(num, wt, eb)
			if sn < 0 {
				return out, errDecode
			}
			eb = eb[sn:]
		}
	}
	(*mp)[key] = val
	out.n = totalN
	return out, nil
}

func mergeMapStringString(dst, src pointer, f *coderFieldInfo, opts mergeOptions) {
	srcm := *(*map[string]string)(src.p)
	if len(srcm) == 0 {
		return
	}
	dstp := (*map[string]string)(dst.p)
	if *dstp == nil {
		*dstp = make(map[string]string, len(srcm))
	}
	for k, v := range srcm {
		(*dstp)[k] = v
	}
}

// --- Generic scalar map coder for other common map[K]V types ---

type scalarCodec[T any] struct {
	wireType protowire.Type
	tagByte  byte
	size     func(T) int
	append   func([]byte, T) ([]byte, error)
	consume  func([]byte, unmarshalOptions) (T, int, error)
	clone    func(T) T
}

func makeScalarCodec[T any](fd protoreflect.FieldDescriptor, fieldNum protowire.Number) scalarCodec[T] {
	kind := fd.Kind()
	wt := wireTypes[kind]
	tagByte := byte(protowire.EncodeTag(fieldNum, wt))
	checkUTF8 := kind == protoreflect.StringKind && strs.EnforceUTF8(fd)

	var zero T
	switch any(zero).(type) {
	case string:
		return scalarCodec[T]{
			wireType: protowire.BytesType,
			tagByte:  tagByte,
			size: func(v T) int {
				s := any(v).(string)
				return 1 + protowire.SizeBytes(len(s))
			},
			append: func(b []byte, v T) ([]byte, error) {
				s := any(v).(string)
				if checkUTF8 && !utf8.ValidString(s) {
					return b, errInvalidUTF8{}
				}
				b = append(b, tagByte)
				return protowire.AppendString(b, s), nil
			},
			consume: func(b []byte, opts unmarshalOptions) (T, int, error) {
				sb, n := protowire.ConsumeBytes(b)
				if n < 0 {
					return zero, 0, errDecode
				}
				if checkUTF8 && !utf8.Valid(sb) {
					return zero, 0, errInvalidUTF8{}
				}
				var s string
				if opts.AliasStringsAndBytes() {
					s = strs.UnsafeString(sb)
				} else {
					s = string(sb)
				}
				return any(s).(T), n, nil
			},
		}
	case []byte:
		return scalarCodec[T]{
			wireType: protowire.BytesType,
			tagByte:  tagByte,
			size: func(v T) int {
				bs := any(v).([]byte)
				return 1 + protowire.SizeBytes(len(bs))
			},
			append: func(b []byte, v T) ([]byte, error) {
				bs := any(v).([]byte)
				b = append(b, tagByte)
				return protowire.AppendBytes(b, bs), nil
			},
			consume: func(b []byte, opts unmarshalOptions) (T, int, error) {
				sb, n := protowire.ConsumeBytes(b)
				if n < 0 {
					return zero, 0, errDecode
				}
				var out []byte
				if opts.AliasStringsAndBytes() {
					out = sb
				} else {
					out = append(emptyBuf[:], sb...)
				}
				return any(out).(T), n, nil
			},
			clone: func(v T) T {
				bs := any(v).([]byte)
				if bs == nil {
					return any(emptyBuf[:]).(T)
				}
				return any(append(emptyBuf[:], bs...)).(T)
			},
		}
	case bool:
		return scalarCodec[T]{
			wireType: protowire.VarintType,
			tagByte:  tagByte,
			size:     func(T) int { return 2 },
			append: func(b []byte, v T) ([]byte, error) {
				if any(v).(bool) {
					return append(b, tagByte, 1), nil
				}
				return append(b, tagByte, 0), nil
			},
			consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
				u, n := protowire.ConsumeVarint(b)
				if n < 0 {
					return zero, 0, errDecode
				}
				return any(protowire.DecodeBool(u)).(T), n, nil
			},
		}
	case int32:
		switch kind {
		case protoreflect.Int32Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(uint64(any(v).(int32))) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, uint64(any(v).(int32))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(int32(u)).(T), n, nil
				},
			}
		case protoreflect.Sint32Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(protowire.EncodeZigZag(int64(any(v).(int32)))) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, protowire.EncodeZigZag(int64(any(v).(int32)))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(int32(protowire.DecodeZigZag(u))).(T), n, nil
				},
			}
		case protoreflect.Sfixed32Kind:
			return scalarCodec[T]{
				wireType: protowire.Fixed32Type,
				tagByte:  tagByte,
				size:     func(T) int { return 5 },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return binary.LittleEndian.AppendUint32(b, uint32(any(v).(int32))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeFixed32(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(int32(u)).(T), n, nil
				},
			}
		}
	case uint32:
		switch kind {
		case protoreflect.Uint32Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(uint64(any(v).(uint32))) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, uint64(any(v).(uint32))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(uint32(u)).(T), n, nil
				},
			}
		case protoreflect.Fixed32Kind:
			return scalarCodec[T]{
				wireType: protowire.Fixed32Type,
				tagByte:  tagByte,
				size:     func(T) int { return 5 },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return binary.LittleEndian.AppendUint32(b, any(v).(uint32)), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeFixed32(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(u).(T), n, nil
				},
			}
		}
	case int64:
		switch kind {
		case protoreflect.Int64Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(uint64(any(v).(int64))) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, uint64(any(v).(int64))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(int64(u)).(T), n, nil
				},
			}
		case protoreflect.Sint64Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(protowire.EncodeZigZag(any(v).(int64))) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, protowire.EncodeZigZag(any(v).(int64))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(protowire.DecodeZigZag(u)).(T), n, nil
				},
			}
		case protoreflect.Sfixed64Kind:
			return scalarCodec[T]{
				wireType: protowire.Fixed64Type,
				tagByte:  tagByte,
				size:     func(T) int { return 9 },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return binary.LittleEndian.AppendUint64(b, uint64(any(v).(int64))), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeFixed64(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(int64(u)).(T), n, nil
				},
			}
		}
	case uint64:
		switch kind {
		case protoreflect.Uint64Kind:
			return scalarCodec[T]{
				wireType: protowire.VarintType,
				tagByte:  tagByte,
				size:     func(v T) int { return 1 + protowire.SizeVarint(any(v).(uint64)) },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return protowire.AppendVarint(b, any(v).(uint64)), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeVarint(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(u).(T), n, nil
				},
			}
		case protoreflect.Fixed64Kind:
			return scalarCodec[T]{
				wireType: protowire.Fixed64Type,
				tagByte:  tagByte,
				size:     func(T) int { return 9 },
				append: func(b []byte, v T) ([]byte, error) {
					b = append(b, tagByte)
					return binary.LittleEndian.AppendUint64(b, any(v).(uint64)), nil
				},
				consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
					u, n := protowire.ConsumeFixed64(b)
					if n < 0 {
						return zero, 0, errDecode
					}
					return any(u).(T), n, nil
				},
			}
		}
	case float32:
		return scalarCodec[T]{
			wireType: protowire.Fixed32Type,
			tagByte:  tagByte,
			size:     func(T) int { return 5 },
			append: func(b []byte, v T) ([]byte, error) {
				b = append(b, tagByte)
				return binary.LittleEndian.AppendUint32(b, math.Float32bits(any(v).(float32))), nil
			},
			consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
				u, n := protowire.ConsumeFixed32(b)
				if n < 0 {
					return zero, 0, errDecode
				}
				return any(math.Float32frombits(u)).(T), n, nil
			},
		}
	case float64:
		return scalarCodec[T]{
			wireType: protowire.Fixed64Type,
			tagByte:  tagByte,
			size:     func(T) int { return 9 },
			append: func(b []byte, v T) ([]byte, error) {
				b = append(b, tagByte)
				return binary.LittleEndian.AppendUint64(b, math.Float64bits(any(v).(float64))), nil
			},
			consume: func(b []byte, _ unmarshalOptions) (T, int, error) {
				u, n := protowire.ConsumeFixed64(b)
				if n < 0 {
					return zero, 0, errDecode
				}
				return any(math.Float64frombits(u)).(T), n, nil
			},
		}
	}
	panic("unsupported scalar map codec")
}

func makeScalarMapCoder[K cmp.Ordered, V any](keyField, valField protoreflect.FieldDescriptor) pointerCoderFuncs {
	kc := makeScalarCodec[K](keyField, genid.MapEntry_Key_field_number)
	vc := makeScalarCodec[V](valField, genid.MapEntry_Value_field_number)
	return pointerCoderFuncs{
		size: func(p pointer, f *coderFieldInfo, opts marshalOptions) int {
			m := *(*map[K]V)(p.p)
			if len(m) == 0 {
				return 0
			}
			n := 0
			for k, v := range m {
				entrySize := kc.size(k) + vc.size(v)
				n += f.tagsize + protowire.SizeBytes(entrySize)
			}
			return n
		},
		marshal: func(b []byte, p pointer, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
			m := *(*map[K]V)(p.p)
			if len(m) == 0 {
				return b, nil
			}
			var err error
			if opts.Deterministic() {
				keys := make([]K, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for _, k := range keys {
					v := m[k]
					entrySize := kc.size(k) + vc.size(v)
					b = protowire.AppendVarint(b, f.wiretag)
					b = protowire.AppendVarint(b, uint64(entrySize))
					b, err = kc.append(b, k)
					if err != nil {
						return b, err
					}
					b, err = vc.append(b, v)
					if err != nil {
						return b, err
					}
				}
				return b, nil
			}
			for k, v := range m {
				entrySize := kc.size(k) + vc.size(v)
				b = protowire.AppendVarint(b, f.wiretag)
				b = protowire.AppendVarint(b, uint64(entrySize))
				b, err = kc.append(b, k)
				if err != nil {
					return b, err
				}
				b, err = vc.append(b, v)
				if err != nil {
					return b, err
				}
			}
			return b, nil
		},
		unmarshal: func(b []byte, p pointer, wtyp protowire.Type, f *coderFieldInfo, opts unmarshalOptions) (out unmarshalOutput, err error) {
			mp := (*map[K]V)(p.p)
			if *mp == nil {
				*mp = make(map[K]V)
			}
			if opts.depth--; opts.depth < 0 {
				return out, errRecursionDepth
			}
			if wtyp != protowire.BytesType {
				return out, errUnknown
			}
			eb, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return out, errDecode
			}
			var key K
			var val V
			if vc.clone != nil {
				// For []byte values, default to non-nil empty slice matching valConv.New().
				val = vc.clone(val)
			}
			for len(eb) > 0 {
				num, wt, tn := protowire.ConsumeTag(eb)
				if tn < 0 || num > protowire.MaxValidNumber {
					return out, errDecode
				}
				eb = eb[tn:]
				switch {
				case num == genid.MapEntry_Key_field_number && wt == kc.wireType:
					var vn int
					key, vn, err = kc.consume(eb, opts)
					if err != nil {
						return out, err
					}
					eb = eb[vn:]
				case num == genid.MapEntry_Value_field_number && wt == vc.wireType:
					var vn int
					val, vn, err = vc.consume(eb, opts)
					if err != nil {
						return out, err
					}
					eb = eb[vn:]
				default:
					vn := protowire.ConsumeFieldValue(num, wt, eb)
					if vn < 0 {
						return out, errDecode
					}
					eb = eb[vn:]
				}
			}
			(*mp)[key] = val
			out.n = n
			return out, nil
		},
		merge: func(dst, src pointer, f *coderFieldInfo, opts mergeOptions) {
			srcm := *(*map[K]V)(src.p)
			if len(srcm) == 0 {
				return
			}
			dstp := (*map[K]V)(dst.p)
			if *dstp == nil {
				*dstp = make(map[K]V, len(srcm))
			}
			if vc.clone != nil {
				for k, v := range srcm {
					(*dstp)[k] = vc.clone(v)
				}
			} else {
				for k, v := range srcm {
					(*dstp)[k] = v
				}
			}
		},
	}
}
