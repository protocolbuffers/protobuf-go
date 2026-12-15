// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"cmp"
	"reflect"
	"slices"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/internal/errors"
	"google.golang.org/protobuf/internal/genid"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type mapInfo struct {
	goType     reflect.Type
	keyWiretag uint64
	valWiretag uint64
	keyFuncs   valueCoderFuncs
	valFuncs   valueCoderFuncs
	keyZero    protoreflect.Value
	keyKind    protoreflect.Kind
	conv       *mapConverter
}

func encoderFuncsForMap(fd protoreflect.FieldDescriptor, ft reflect.Type) (valueMessage *MessageInfo, funcs pointerCoderFuncs) {
	if fastFuncs, ok := fastMapCoder(fd, ft); ok {
		return nil, fastFuncs
	}
	keyField := fd.MapKey()
	valField := fd.MapValue()
	keyWiretag := protowire.EncodeTag(1, wireTypes[keyField.Kind()])
	valWiretag := protowire.EncodeTag(2, wireTypes[valField.Kind()])
	keyFuncs := encoderFuncsForValue(keyField)
	valFuncs := encoderFuncsForValue(valField)
	conv := newMapConverter(ft, fd)

	mapi := &mapInfo{
		goType:     ft,
		keyWiretag: keyWiretag,
		valWiretag: valWiretag,
		keyFuncs:   keyFuncs,
		valFuncs:   valFuncs,
		keyZero:    keyField.Default(),
		keyKind:    keyField.Kind(),
		conv:       conv,
	}
	if valField.Kind() == protoreflect.MessageKind {
		valueMessage = getMessageInfo(ft.Elem())
	}

	funcs = pointerCoderFuncs{
		size: func(p pointer, f *coderFieldInfo, opts marshalOptions) int {
			return sizeMap(p.AsValueOf(ft).Elem(), mapi, f, opts)
		},
		marshal: func(b []byte, p pointer, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
			return appendMap(b, p.AsValueOf(ft).Elem(), mapi, f, opts)
		},
		unmarshal: func(b []byte, p pointer, wtyp protowire.Type, f *coderFieldInfo, opts unmarshalOptions) (unmarshalOutput, error) {
			mp := p.AsValueOf(ft)
			if mp.Elem().IsNil() {
				mp.Elem().Set(reflect.MakeMap(mapi.goType))
			}
			if f.mi == nil {
				return consumeMap(b, mp.Elem(), wtyp, mapi, f, opts)
			} else {
				return consumeMapOfMessage(b, mp.Elem(), wtyp, mapi, f, opts)
			}
		},
	}
	switch valField.Kind() {
	case protoreflect.MessageKind:
		funcs.merge = func(dst, src pointer, f *coderFieldInfo, opts mergeOptions) {
			mergeMapOfMessage(dst, src, mapi, f, opts)
		}
	case protoreflect.BytesKind:
		funcs.merge = func(dst, src pointer, f *coderFieldInfo, opts mergeOptions) {
			mergeMapOfBytes(dst, src, mapi, f, opts)
		}
	default:
		funcs.merge = func(dst, src pointer, f *coderFieldInfo, opts mergeOptions) {
			mergeMap(dst, src, mapi, f, opts)
		}
	}
	if valFuncs.isInit != nil {
		funcs.isInit = func(p pointer, f *coderFieldInfo) error {
			return isInitMap(p.AsValueOf(ft).Elem(), mapi, f)
		}
	}
	return valueMessage, funcs
}

const (
	mapKeyTagSize = 1 // field 1, tag size 1.
	mapValTagSize = 1 // field 2, tag size 2.
)

func sizeMap(mapv reflect.Value, mapi *mapInfo, f *coderFieldInfo, opts marshalOptions) int {
	if mapv.Len() == 0 {
		return 0
	}
	n := 0
	kv := mapi.conv.kvPool.get()
	defer mapi.conv.kvPool.put(kv)
	iter := mapv.MapRange()
	for iter.Next() {
		key := mapi.conv.keyConv.PBValueOf(kv.key(iter))
		keySize := mapi.keyFuncs.size(key, mapKeyTagSize, opts)
		var valSize int
		if f.mi == nil {
			value := mapi.conv.valConv.PBValueOf(kv.value(iter))
			valSize = mapi.valFuncs.size(value, mapValTagSize, opts)
		} else {
			p := pointerOfValue(iter.Value())
			valSize += mapValTagSize
			valSize += protowire.SizeBytes(f.mi.sizePointer(p, opts))
		}
		n += f.tagsize + protowire.SizeBytes(keySize+valSize)
	}
	return n
}

func consumeMap(b []byte, mapv reflect.Value, wtyp protowire.Type, mapi *mapInfo, f *coderFieldInfo, opts unmarshalOptions) (out unmarshalOutput, err error) {
	if opts.depth--; opts.depth < 0 {
		return out, errRecursionDepth
	}
	if wtyp != protowire.BytesType {
		return out, errUnknown
	}
	b, n := protowire.ConsumeBytes(b)
	if n < 0 {
		return out, errDecode
	}
	var (
		key = mapi.keyZero
		val = mapi.conv.valConv.New()
	)
	for len(b) > 0 {
		num, wtyp, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out, errDecode
		}
		if num > protowire.MaxValidNumber {
			return out, errDecode
		}
		b = b[n:]
		err := errUnknown
		switch num {
		case genid.MapEntry_Key_field_number:
			var v protoreflect.Value
			var o unmarshalOutput
			v, o, err = mapi.keyFuncs.unmarshal(b, key, num, wtyp, opts)
			if err != nil {
				break
			}
			key = v
			n = o.n
		case genid.MapEntry_Value_field_number:
			var v protoreflect.Value
			var o unmarshalOutput
			v, o, err = mapi.valFuncs.unmarshal(b, val, num, wtyp, opts)
			if err != nil {
				break
			}
			val = v
			n = o.n
		}
		if err == errUnknown {
			n = protowire.ConsumeFieldValue(num, wtyp, b)
			if n < 0 {
				return out, errDecode
			}
		} else if err != nil {
			return out, err
		}
		b = b[n:]
	}
	mapv.SetMapIndex(mapi.conv.keyConv.GoValueOf(key), mapi.conv.valConv.GoValueOf(val))
	out.n = n
	return out, nil
}

func consumeMapOfMessage(b []byte, mapv reflect.Value, wtyp protowire.Type, mapi *mapInfo, f *coderFieldInfo, opts unmarshalOptions) (out unmarshalOutput, err error) {
	if opts.depth--; opts.depth < 0 {
		return out, errRecursionDepth
	}
	if wtyp != protowire.BytesType {
		return out, errUnknown
	}
	b, n := protowire.ConsumeBytes(b)
	if n < 0 {
		return out, errDecode
	}
	var (
		key = mapi.keyZero
		val = reflect.New(f.mi.GoReflectType.Elem())
	)
	for len(b) > 0 {
		num, wtyp, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out, errDecode
		}
		if num > protowire.MaxValidNumber {
			return out, errDecode
		}
		b = b[n:]
		err := errUnknown
		switch num {
		case 1:
			var v protoreflect.Value
			var o unmarshalOutput
			v, o, err = mapi.keyFuncs.unmarshal(b, key, num, wtyp, opts)
			if err != nil {
				break
			}
			key = v
			n = o.n
		case 2:
			if wtyp != protowire.BytesType {
				break
			}
			var v []byte
			v, n = protowire.ConsumeBytes(b)
			if n < 0 {
				return out, errDecode
			}
			var o unmarshalOutput
			o, err = f.mi.unmarshalPointer(v, pointerOfValue(val), 0, opts)
			if o.initialized {
				// Consider this map item initialized so long as we see
				// an initialized value.
				out.initialized = true
			}
		}
		if err == errUnknown {
			n = protowire.ConsumeFieldValue(num, wtyp, b)
			if n < 0 {
				return out, errDecode
			}
		} else if err != nil {
			return out, err
		}
		b = b[n:]
	}
	mapv.SetMapIndex(mapi.conv.keyConv.GoValueOf(key), val)
	out.n = n
	return out, nil
}

func appendMapItem(b []byte, keyrv, valrv reflect.Value, mapi *mapInfo, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
	if f.mi == nil {
		key := mapi.conv.keyConv.PBValueOf(keyrv)
		val := mapi.conv.valConv.PBValueOf(valrv)
		size := 0
		size += mapi.keyFuncs.size(key, mapKeyTagSize, opts)
		size += mapi.valFuncs.size(val, mapValTagSize, opts)
		b = protowire.AppendVarint(b, uint64(size))
		before := len(b)
		b, err := mapi.keyFuncs.marshal(b, key, mapi.keyWiretag, opts)
		if err != nil {
			return nil, err
		}
		b, err = mapi.valFuncs.marshal(b, val, mapi.valWiretag, opts)
		if measuredSize := len(b) - before; size != measuredSize && err == nil {
			return nil, errors.MismatchedSizeCalculation(size, measuredSize)
		}
		return b, err
	} else {
		key := mapi.conv.keyConv.PBValueOf(keyrv)
		val := pointerOfValue(valrv)
		valSize := f.mi.sizePointer(val, opts)
		size := 0
		size += mapi.keyFuncs.size(key, mapKeyTagSize, opts)
		size += mapValTagSize + protowire.SizeBytes(valSize)
		b = protowire.AppendVarint(b, uint64(size))
		b, err := mapi.keyFuncs.marshal(b, key, mapi.keyWiretag, opts)
		if err != nil {
			return nil, err
		}
		b = protowire.AppendVarint(b, mapi.valWiretag)
		b = protowire.AppendVarint(b, uint64(valSize))
		before := len(b)
		b, err = f.mi.marshalAppendPointer(b, val, opts)
		if measuredSize := len(b) - before; valSize != measuredSize && err == nil {
			return nil, errors.MismatchedSizeCalculation(valSize, measuredSize)
		}
		return b, err
	}
}

func appendMap(b []byte, mapv reflect.Value, mapi *mapInfo, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
	if mapv.Len() == 0 {
		return b, nil
	}
	if opts.Deterministic() {
		return appendMapDeterministic(b, mapv, mapi, f, opts)
	}
	kv := mapi.conv.kvPool.get()
	defer mapi.conv.kvPool.put(kv)
	iter := mapv.MapRange()
	for iter.Next() {
		var err error
		b = protowire.AppendVarint(b, f.wiretag)
		b, err = appendMapItem(b, kv.key(iter), kv.value(iter), mapi, f, opts)
		if err != nil {
			return b, err
		}
	}
	return b, nil
}

func appendMapDeterministic(b []byte, mapv reflect.Value, mapi *mapInfo, f *coderFieldInfo, opts marshalOptions) ([]byte, error) {
	keys := mapv.MapKeys()
	switch kind := mapv.Type().Key().Kind(); kind {
	case reflect.Bool:
		slices.SortFunc(keys, func(x, y reflect.Value) int {
			if x.Bool() == y.Bool() {
				return 0
			}
			if x.Bool() {
				return 1
			}
			return -1
		})
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		slices.SortFunc(keys, func(x, y reflect.Value) int {
			return cmp.Compare(x.Int(), y.Int())
		})
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		slices.SortFunc(keys, func(x, y reflect.Value) int {
			return cmp.Compare(x.Uint(), y.Uint())
		})
	case reflect.Float32, reflect.Float64:
		slices.SortFunc(keys, func(x, y reflect.Value) int {
			return cmp.Compare(x.Float(), y.Float())
		})
	case reflect.String:
		slices.SortFunc(keys, func(x, y reflect.Value) int {
			return cmp.Compare(x.String(), y.String())
		})
	default:
		panic("invalid kind: " + kind.String())
	}
	for _, key := range keys {
		var err error
		b = protowire.AppendVarint(b, f.wiretag)
		b, err = appendMapItem(b, key, mapv.MapIndex(key), mapi, f, opts)
		if err != nil {
			return b, err
		}
	}
	return b, nil
}

func isInitMap(mapv reflect.Value, mapi *mapInfo, f *coderFieldInfo) error {
	// MapRange Value() is used directly since map values here are message pointers
	// and do not allocate, or only need a single value check.
	if mi := f.mi; mi != nil {
		mi.init()
		if !mi.needsInitCheck {
			return nil
		}
		iter := mapv.MapRange()
		for iter.Next() {
			val := pointerOfValue(iter.Value())
			if err := mi.checkInitializedPointer(val); err != nil {
				return err
			}
		}
	} else {
		iter := mapv.MapRange()
		for iter.Next() {
			val := mapi.conv.valConv.PBValueOf(iter.Value())
			if err := mapi.valFuncs.isInit(val); err != nil {
				return err
			}
		}
	}
	return nil
}

func mergeMap(dst, src pointer, mapi *mapInfo, f *coderFieldInfo, opts mergeOptions) {
	srcm := src.AsValueOf(f.ft).Elem()
	if srcm.Len() == 0 {
		return
	}
	dstm := dst.AsValueOf(f.ft).Elem()
	if dstm.IsNil() {
		dstm.Set(reflect.MakeMapWithSize(f.ft, srcm.Len()))
	}
	kv := mapi.conv.kvPool.get()
	defer mapi.conv.kvPool.put(kv)
	iter := srcm.MapRange()
	for iter.Next() {
		dstm.SetMapIndex(kv.key(iter), kv.value(iter))
	}
}

func mergeMapOfBytes(dst, src pointer, mapi *mapInfo, f *coderFieldInfo, opts mergeOptions) {
	srcm := src.AsValueOf(f.ft).Elem()
	if srcm.Len() == 0 {
		return
	}
	dstm := dst.AsValueOf(f.ft).Elem()
	if dstm.IsNil() {
		dstm.Set(reflect.MakeMapWithSize(f.ft, srcm.Len()))
	}
	kv := mapi.conv.kvPool.get()
	defer mapi.conv.kvPool.put(kv)
	iter := srcm.MapRange()
	for iter.Next() {
		dstm.SetMapIndex(kv.key(iter), reflect.ValueOf(append(emptyBuf[:], kv.value(iter).Bytes()...)))
	}
}

func mergeMapOfMessage(dst, src pointer, mapi *mapInfo, f *coderFieldInfo, opts mergeOptions) {
	srcm := src.AsValueOf(f.ft).Elem()
	if srcm.Len() == 0 {
		return
	}
	dstm := dst.AsValueOf(f.ft).Elem()
	if dstm.IsNil() {
		dstm.Set(reflect.MakeMapWithSize(f.ft, srcm.Len()))
	}
	kv := mapi.conv.kvPool.get()
	defer mapi.conv.kvPool.put(kv)
	iter := srcm.MapRange()
	for iter.Next() {
		v := iter.Value()
		val := reflect.New(f.ft.Elem().Elem())
		if f.mi != nil {
			f.mi.mergePointer(pointerOfValue(val), pointerOfValue(v), opts)
		} else {
			opts.Merge(asMessage(val), asMessage(v))
		}
		dstm.SetMapIndex(kv.key(iter), val)
	}
}
