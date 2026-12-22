// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl_test

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	pimpl "google.golang.org/protobuf/internal/impl"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	testpb "google.golang.org/protobuf/internal/testprotos/test"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestExtensionType(t *testing.T) {
	cmpOpts := cmp.Options{
		cmp.Comparer(func(x, y proto.Message) bool {
			return proto.Equal(x, y)
		}),
	}
	for _, test := range []struct {
		xt    protoreflect.ExtensionType
		value any
	}{
		{
			xt:    testpb.E_OptionalInt32,
			value: int32(0),
		},
		{
			xt:    testpb.E_OptionalInt64,
			value: int64(0),
		},
		{
			xt:    testpb.E_OptionalUint32,
			value: uint32(0),
		},
		{
			xt:    testpb.E_OptionalUint64,
			value: uint64(0),
		},
		{
			xt:    testpb.E_OptionalFloat,
			value: float32(0),
		},
		{
			xt:    testpb.E_OptionalDouble,
			value: float64(0),
		},
		{
			xt:    testpb.E_OptionalBool,
			value: true,
		},
		{
			xt:    testpb.E_OptionalString,
			value: "",
		},
		{
			xt:    testpb.E_OptionalBytes,
			value: []byte{},
		},
		{
			xt:    testpb.E_OptionalNestedMessage,
			value: &testpb.TestAllExtensions_NestedMessage{},
		},
		{
			xt:    testpb.E_OptionalNestedEnum,
			value: testpb.TestAllTypes_FOO,
		},
		{
			xt:    testpb.E_RepeatedInt32,
			value: []int32{0},
		},
		{
			xt:    testpb.E_RepeatedInt64,
			value: []int64{0},
		},
		{
			xt:    testpb.E_RepeatedUint32,
			value: []uint32{0},
		},
		{
			xt:    testpb.E_RepeatedUint64,
			value: []uint64{0},
		},
		{
			xt:    testpb.E_RepeatedFloat,
			value: []float32{0},
		},
		{
			xt:    testpb.E_RepeatedDouble,
			value: []float64{0},
		},
		{
			xt:    testpb.E_RepeatedBool,
			value: []bool{true},
		},
		{
			xt:    testpb.E_RepeatedString,
			value: []string{""},
		},
		{
			xt:    testpb.E_RepeatedBytes,
			value: [][]byte{nil},
		},
		{
			xt:    testpb.E_RepeatedNestedMessage,
			value: []*testpb.TestAllExtensions_NestedMessage{{}},
		},
		{
			xt:    testpb.E_RepeatedNestedEnum,
			value: []testpb.TestAllTypes_NestedEnum{testpb.TestAllTypes_FOO},
		},
	} {
		name := test.xt.TypeDescriptor().FullName()
		t.Run(fmt.Sprint(name), func(t *testing.T) {
			if !test.xt.IsValidInterface(test.value) {
				t.Fatalf("IsValidInterface(%[1]T(%[1]v)) = false, want true", test.value)
			}
			v := test.xt.ValueOf(test.value)
			if !test.xt.IsValidValue(v) {
				t.Fatalf("IsValidValue(%[1]T(%[1]v)) = false, want true", v)
			}
			if got, want := test.xt.InterfaceOf(v), test.value; !cmp.Equal(got, want, cmpOpts) {
				t.Fatalf("round trip InterfaceOf(ValueOf(x)) = %v, want %v", got, want)
			}
		})
	}
}

type overrideNumberExtDesc struct {
	protoreflect.ExtensionDescriptor
	num protoreflect.FieldNumber
}

func (d overrideNumberExtDesc) Number() protoreflect.FieldNumber { return d.num }

func TestExtensionCheckFieldCache(t *testing.T) {
	baseDesc := testpb.E_OptionalInt32.TypeDescriptor().Descriptor()
	parentDesc := (&testpb.TestAllExtensions{}).ProtoReflect().Descriptor()

	t.Run("reinit_clears_cached_message_info", func(t *testing.T) {
		var xi pimpl.ExtensionInfo
		pimpl.InitExtensionInfo(&xi, baseDesc, reflect.TypeOf(int32(0)))
		m := &testpb.TestAllExtensions{}
		if proto.HasExtension(m, &xi) {
			t.Fatalf("proto.HasExtension(empty, &xi) = true, want false")
		}
		// Re-initializing xi with an out-of-range or non-positive field number must clear
		// extendedMI and must not populate extendedMI on a failing validation.
		for _, tc := range []struct {
			name string
			num  protoreflect.FieldNumber
		}{
			{"out_of_range", 536870912},
			{"zero", 0},
		} {
			pimpl.InitExtensionInfo(&xi, overrideNumberExtDesc{ExtensionDescriptor: baseDesc, num: tc.num}, reflect.TypeOf(int32(0)))
			for _, pass := range []string{"first", "second"} {
				func() {
					defer func() {
						if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "outside the extension range") {
							t.Errorf("proto.HasExtension(%s, %s) panic = %v, want outside the extension range", tc.name, pass, r)
						}
					}()
					proto.HasExtension(m, &xi)
				}()
			}
		}
	})

	t.Run("wrong_containing_message", func(t *testing.T) {
		var xi pimpl.ExtensionInfo
		pimpl.InitExtensionInfo(&xi, overrideNumberExtDesc{ExtensionDescriptor: baseDesc, num: 9999}, reflect.TypeOf(int32(0)))
		other := (&descriptorpb.MessageOptions{}).ProtoReflect()
		for _, pass := range []string{"first", "second"} {
			func() {
				defer func() {
					if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "mismatching containing message") {
						t.Errorf("Message.Has(%s) wrong containing message panic = %v, want mismatching containing message", pass, r)
					}
				}()
				other.Has(xi.TypeDescriptor())
			}()
		}
	})

	t.Run("known_field_collision", func(t *testing.T) {
		m := &descriptorpb.MessageOptions{}
		optDesc := m.ProtoReflect().Descriptor()
		fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
			Name:       proto.String("collide.proto"),
			Package:    proto.String("test"),
			Dependency: []string{optDesc.ParentFile().Path()},
			Extension: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("ext"),
				Extendee: proto.String("." + string(optDesc.FullName())),
				Number:   proto.Int32(1000),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
			}},
		}, protoregistry.GlobalFiles)
		if err != nil {
			t.Fatalf("protodesc.NewFile: %v", err)
		}
		// Cover both dense field 1 (message_set_wire_format) and sparse field 999 (uninterpreted_option).
		for _, num := range []protoreflect.FieldNumber{1, 999} {
			var xi pimpl.ExtensionInfo
			pimpl.InitExtensionInfo(&xi, overrideNumberExtDesc{ExtensionDescriptor: fd.Extensions().Get(0), num: num}, reflect.TypeOf(int32(0)))
			for _, pass := range []string{"first", "second"} {
				func() {
					defer func() {
						if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "mismatching field") {
							t.Errorf("proto.HasExtension(field=%d, %s) collision panic = %v, want mismatching field", num, pass, r)
						}
					}()
					proto.HasExtension(m, &xi)
				}()
			}
		}
	})

	t.Run("distinct_message_info_same_fullname", func(t *testing.T) {
		type altMsg struct {
			state         pimpl.MessageState
			unknownFields pimpl.UnknownFields
			extFields     pimpl.ExtensionFields
		}
		noRangeFile, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
			Name:        proto.String("alt_norange.proto"),
			Package:     proto.String(string(parentDesc.ParentFile().Package())),
			MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String(string(parentDesc.Name()))}},
		}, nil)
		if err != nil {
			t.Fatalf("protodesc.NewFile: %v", err)
		}
		miNoRange := &pimpl.MessageInfo{
			GoReflectType: reflect.TypeOf((*altMsg)(nil)),
			Desc:          noRangeFile.Messages().Get(0),
		}
		miWithRange := &pimpl.MessageInfo{
			GoReflectType: reflect.TypeOf((*altMsg)(nil)),
			Desc:          parentDesc,
		}

		var xi pimpl.ExtensionInfo
		pimpl.InitExtensionInfo(&xi, baseDesc, reflect.TypeOf(int32(0)))
		m := &testpb.TestAllExtensions{}
		// Race cold extendedMI CAS from nil alongside an uncached MessageInfo sharing FullName.
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a := &altMsg{}
				if miWithRange.MessageOf(a).Has(xi.TypeDescriptor()) {
					t.Errorf("altMsg Has(empty) = true, want false")
				}
				if m.ProtoReflect().Has(xi.TypeDescriptor()) {
					t.Errorf("TestAllExtensions Has(empty) = true, want false")
				}
			}()
		}
		wg.Wait()
		// Distinct MessageInfo with matching FullName but no extension range must still panic.
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "outside the extension range") {
					t.Errorf("Message.Has distinct MessageInfo without extension range panic = %v, want outside the extension range", r)
				}
			}()
			miNoRange.MessageOf(&altMsg{}).Has(xi.TypeDescriptor())
		}()
	})
}
