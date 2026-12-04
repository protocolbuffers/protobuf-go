// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/internal/protolazy"
	"google.golang.org/protobuf/reflect/protoregistry"
)

func TestUnmarshalPointerGroupNotLazy(t *testing.T) {
	type msg struct {
		lazy     *protolazy.XXX_lazyUnmarshalInfo
		presence [1]uint32
	}
	mi := &MessageInfo{
		coderMessageInfo: coderMessageInfo{
			lazyOffset:     offset(unsafe.Offsetof(msg{}.lazy)),
			presenceOffset: offset(unsafe.Offsetof(msg{}.presence)),
			presenceSize:   1,
		},
		initDone: 1,
	}
	opts := unmarshalOptions{resolver: protoregistry.GlobalTypes, depth: 10}

	var groupMsg msg
	b := protowire.AppendTag(nil, 1, protowire.EndGroupType)
	if _, err := mi.unmarshalPointer(b, pointer{p: unsafe.Pointer(&groupMsg)}, 1, opts); err != nil {
		t.Fatalf("unmarshalPointer(group) failed: %v", err)
	}
	if groupMsg.lazy != nil {
		t.Fatalf("groupMsg.lazy = %+v, want nil for group", groupMsg.lazy)
	}

	var subMsg msg
	if _, err := mi.unmarshalPointer(nil, pointer{p: unsafe.Pointer(&subMsg)}, 0, opts); err != nil {
		t.Fatalf("unmarshalPointer(non-group) failed: %v", err)
	}
	if LazyEnabled() && subMsg.lazy == nil {
		t.Fatalf("subMsg.lazy = nil, want non-nil when LazyEnabled")
	}
}

func TestLazyUnmarshalDecodeError(t *testing.T) {
	type child struct{}
	type parent struct {
		children *[]*child
		lazy     *protolazy.XXX_lazyUnmarshalInfo
		presence [1]uint32
	}
	childMI := &MessageInfo{GoReflectType: reflect.TypeOf((*child)(nil)), initDone: 1}
	mi := &MessageInfo{
		Desc: aberrantLoadMessageDesc(reflect.TypeOf((*parent)(nil)), "test.Parent"),
		coderMessageInfo: coderMessageInfo{
			coderFields: map[protowire.Number]*coderFieldInfo{
				1: {
					num:       1,
					offset:    offset(unsafe.Offsetof(parent{}.children)),
					ft:        reflect.TypeOf((*[]*child)(nil)),
					mi:        childMI,
					isLazy:    true,
					isPointer: true,
					funcs:     pointerCoderFuncs{unmarshal: consumeOpaqueMessageSlice},
				},
			},
			lazyOffset:     offset(unsafe.Offsetof(parent{}.lazy)),
			presenceOffset: offset(unsafe.Offsetof(parent{}.presence)),
			presenceSize:   1,
		},
		initDone: 1,
	}

	bad := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte{0x80})
	wrongWire := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 42)
	for _, tc := range []struct {
		name      string
		buf       []byte
		wantPanic string
	}{
		{"decode_error", bad, "decode failure"},
		{"nil_after_skip", wrongWire, "failed to decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lazyInfo := &protolazy.XXX_lazyUnmarshalInfo{}
			lazyInfo.SetBuffer(tc.buf)
			lazyInfo.SetIndex([]protolazy.IndexEntry{{FieldNum: 1, Start: 0, End: uint32(len(tc.buf))}})
			m := parent{lazy: lazyInfo}
			defer func() {
				if r := recover(); !strings.Contains(fmt.Sprint(r), tc.wantPanic) {
					t.Fatalf("lazyUnmarshal panic = %v, want substring %q", r, tc.wantPanic)
				}
				if m.children != nil {
					t.Fatalf("lazyUnmarshal published non-nil field on error: %v", m.children)
				}
			}()
			mi.lazyUnmarshal(pointer{p: unsafe.Pointer(&m)}, 1)
		})
	}
}
