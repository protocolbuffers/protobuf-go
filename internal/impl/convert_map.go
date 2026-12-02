// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"fmt"
	"reflect"
	"sync"

	"google.golang.org/protobuf/reflect/protoreflect"
)

type mapConverter struct {
	goType           reflect.Type // map[K]V
	keyConv, valConv Converter
	kvPool           *mapKVPool
}

func newMapConverter(t reflect.Type, fd protoreflect.FieldDescriptor) *mapConverter {
	if t.Kind() != reflect.Map {
		panic(fmt.Sprintf("invalid Go type %v for field %v", t, fd.FullName()))
	}
	return &mapConverter{
		goType:  t,
		keyConv: newSingularConverter(t.Key(), fd.MapKey()),
		valConv: newSingularConverter(t.Elem(), fd.MapValue()),
		kvPool:  mapKVPoolFor(t),
	}
}

func (c *mapConverter) PBValueOf(v reflect.Value) protoreflect.Value {
	if v.Type() != c.goType {
		panic(fmt.Sprintf("invalid type: got %v, want %v", v.Type(), c.goType))
	}
	return protoreflect.ValueOfMap(&mapReflect{v, c})
}

func (c *mapConverter) GoValueOf(v protoreflect.Value) reflect.Value {
	return v.Map().(*mapReflect).v
}

func (c *mapConverter) IsValidPB(v protoreflect.Value) bool {
	mapv, ok := v.Interface().(*mapReflect)
	if !ok {
		return false
	}
	return mapv.v.Type() == c.goType
}

func (c *mapConverter) IsValidGo(v reflect.Value) bool {
	return v.IsValid() && v.Type() == c.goType
}

func (c *mapConverter) New() protoreflect.Value {
	return c.PBValueOf(reflect.MakeMap(c.goType))
}

func (c *mapConverter) Zero() protoreflect.Value {
	return c.PBValueOf(reflect.Zero(c.goType))
}

type mapReflect struct {
	v    reflect.Value // map[K]V
	conv *mapConverter
}

func (ms *mapReflect) Len() int {
	return ms.v.Len()
}
func (ms *mapReflect) Has(k protoreflect.MapKey) bool {
	rk := ms.conv.keyConv.GoValueOf(k.Value())
	rv := ms.v.MapIndex(rk)
	return rv.IsValid()
}
func (ms *mapReflect) Get(k protoreflect.MapKey) protoreflect.Value {
	rk := ms.conv.keyConv.GoValueOf(k.Value())
	rv := ms.v.MapIndex(rk)
	if !rv.IsValid() {
		return protoreflect.Value{}
	}
	return ms.conv.valConv.PBValueOf(rv)
}
func (ms *mapReflect) Set(k protoreflect.MapKey, v protoreflect.Value) {
	rk := ms.conv.keyConv.GoValueOf(k.Value())
	rv := ms.conv.valConv.GoValueOf(v)
	ms.v.SetMapIndex(rk, rv)
}
func (ms *mapReflect) Clear(k protoreflect.MapKey) {
	rk := ms.conv.keyConv.GoValueOf(k.Value())
	ms.v.SetMapIndex(rk, reflect.Value{})
}
func (ms *mapReflect) Mutable(k protoreflect.MapKey) protoreflect.Value {
	if _, ok := ms.conv.valConv.(*messageConverter); !ok {
		panic("invalid Mutable on map with non-message value type")
	}
	v := ms.Get(k)
	if !v.IsValid() {
		v = ms.NewValue()
		ms.Set(k, v)
	}
	return v
}
func (ms *mapReflect) Range(f func(protoreflect.MapKey, protoreflect.Value) bool) {
	if ms.v.Len() == 0 {
		return
	}
	kv := ms.conv.kvPool.get()
	defer ms.conv.kvPool.put(kv)
	iter := ms.v.MapRange()
	for iter.Next() {
		k := ms.conv.keyConv.PBValueOf(kv.key(iter)).MapKey()
		v := ms.conv.valConv.PBValueOf(kv.value(iter))
		if !f(k, v) {
			return
		}
	}
}
func (ms *mapReflect) NewValue() protoreflect.Value {
	return ms.conv.valConv.New()
}
func (ms *mapReflect) IsValid() bool {
	return !ms.v.IsNil()
}
func (ms *mapReflect) protoUnwrap() any {
	return ms.v.Interface()
}

var mapKVPools sync.Map // map[mapKVPoolKey]*mapKVPool

type mapKVPoolKey struct {
	k reflect.Type
	v reflect.Type // v is nil when map values don't need a pooled slot
}

type mapKVPool struct {
	pool     sync.Pool
	clearKey bool
	clearVal bool
}

func (p *mapKVPool) get() *mapKV {
	return p.pool.Get().(*mapKV)
}

func (p *mapKVPool) put(kv *mapKV) {
	if p.clearKey {
		kv.k.SetZero()
	}
	if p.clearVal {
		kv.v.SetZero()
	}
	p.pool.Put(kv)
}

func mapKVPoolFor(mapType reflect.Type) *mapKVPool {
	kt := mapType.Key()
	var vt reflect.Type
	if et := mapType.Elem(); needsValueSlot(et) {
		vt = et
	}
	key := mapKVPoolKey{k: kt, v: vt}
	if p, ok := mapKVPools.Load(key); ok {
		return p.(*mapKVPool)
	}
	p := &mapKVPool{
		pool: sync.Pool{
			New: func() any {
				kv := &mapKV{
					k: reflect.New(kt).Elem(),
				}
				if vt != nil {
					kv.v = reflect.New(vt).Elem()
				}
				return kv
			},
		},
		clearKey: hasPointers(kt),
		clearVal: vt != nil && hasPointers(vt),
	}
	out, _ := mapKVPools.LoadOrStore(key, p)
	return out.(*mapKVPool)
}

// mapKV holds reusable addressable key/value slots so iterating a map with
// MapRange does not allocate per entry.
type mapKV struct {
	k reflect.Value
	v reflect.Value
}

func (kv *mapKV) key(iter *reflect.MapIter) reflect.Value {
	kv.k.SetIterKey(iter)
	return kv.k
}

func (kv *mapKV) value(iter *reflect.MapIter) reflect.Value {
	if kv.v.CanSet() {
		kv.v.SetIterValue(iter)
		return kv.v
	}
	return iter.Value()
}

func needsValueSlot(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Struct, reflect.Interface:
		// Pointer values do not allocate on MapIter.Value().
		// Struct and interface values (legacy non-pointer messages) must not use
		// an addressable pooled slot because messageConverter.PBValueOf takes
		// v.Addr(), which would alias the pooled slot across iterations.
		return false
	default:
		return true
	}
}

func hasPointers(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Slice, reflect.String:
		return true
	default:
		return false
	}
}
