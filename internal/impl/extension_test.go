// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package impl_test

import (
	"fmt"
	"reflect"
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

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic, want panic", name)
		}
	}()
	fn()
}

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
		// Re-initializing xi with an out-of-range field number must clear extendedMI
		// and must not populate extendedMI on a failing validation.
		pimpl.InitExtensionInfo(&xi, overrideNumberExtDesc{ExtensionDescriptor: baseDesc, num: 536870912}, reflect.TypeOf(int32(0)))
		mustPanic(t, "HasExtension after reinit out-of-range (1st)", func() {
			proto.HasExtension(m, &xi)
		})
		mustPanic(t, "HasExtension after reinit out-of-range (2nd)", func() {
			proto.HasExtension(m, &xi)
		})
	})

	t.Run("wrong_containing_message", func(t *testing.T) {
		var xi pimpl.ExtensionInfo
		pimpl.InitExtensionInfo(&xi, baseDesc, reflect.TypeOf(int32(0)))
		other := (&descriptorpb.MessageOptions{}).ProtoReflect()
		mustPanic(t, "Has wrong containing message (1st)", func() {
			other.Has(xi.TypeDescriptor())
		})
		mustPanic(t, "Has wrong containing message (2nd)", func() {
			other.Has(xi.TypeDescriptor())
		})
	})

	t.Run("known_field_collision", func(t *testing.T) {
		m := &descriptorpb.MessageOptions{}
		var xi pimpl.ExtensionInfo
		// Field 1 on MessageOptions is known field message_set_wire_format.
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
		pimpl.InitExtensionInfo(&xi, overrideNumberExtDesc{ExtensionDescriptor: fd.Extensions().Get(0), num: 1}, reflect.TypeOf(int32(0)))
		mustPanic(t, "HasExtension on known field collision (1st)", func() {
			proto.HasExtension(m, &xi)
		})
		mustPanic(t, "HasExtension on known field collision (2nd)", func() {
			proto.HasExtension(m, &xi)
		})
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
		// Warm extendedMI on TestAllExtensions's MessageInfo.
		m := &testpb.TestAllExtensions{}
		if m.ProtoReflect().Has(xi.TypeDescriptor()) {
			t.Fatalf("Has(empty) = true, want false")
		}
		// Distinct MessageInfo with matching FullName but no extension range must still panic.
		mustPanic(t, "Has on distinct MessageInfo without extension range", func() {
			miNoRange.MessageOf(&altMsg{}).Has(xi.TypeDescriptor())
		})
		// Distinct valid MessageInfo sharing FullName succeeds concurrently without racing.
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
	})
}

func TestMessageConverterZeroAndInterfaceOf(t *testing.T) {
	xt := testpb.E_OptionalNestedMessage
	z := xt.Zero()
	if got := xt.InterfaceOf(z).(*testpb.TestAllExtensions_NestedMessage); got != nil {
		t.Fatalf("InterfaceOf(Zero()) = %v, want nil", got)
	}
	// Non-regression allocation parity checks (HEAD is already 0-alloc for Zero()).
	var sinkVal protoreflect.Value
	var sinkMsg protoreflect.Message
	var sinkAny any
	if allocs := testing.AllocsPerRun(100, func() { sinkVal = xt.Zero() }); allocs != 0 {
		t.Errorf("Zero() allocs = %v, want 0", allocs)
	}
	msgAllocs := testing.AllocsPerRun(100, func() { sinkMsg = z.Message() })
	if allocs := testing.AllocsPerRun(100, func() { sinkAny = xt.InterfaceOf(z) }); allocs > msgAllocs {
		t.Errorf("InterfaceOf(Zero()) allocs = %v, want <= Value.Message() (%v)", allocs, msgAllocs)
	}
	_, _, _ = sinkVal, sinkMsg, sinkAny

	// Exercise non-nil *messageState and non-nil/nil *messageReflectWrapper paths.
	nested := &testpb.TestAllExtensions_NestedMessage{A: proto.Int32(42)}
	if got := xt.InterfaceOf(protoreflect.ValueOfMessage(nested.ProtoReflect())).(*testpb.TestAllExtensions_NestedMessage); got != nested {
		t.Errorf("InterfaceOf(*messageState) = %p, want %p", got, nested)
	}
	nestedMI := nested.ProtoReflect().Type().(*pimpl.MessageInfo)
	if got := xt.InterfaceOf(protoreflect.ValueOfMessage(nestedMI.MessageOf(nested))).(*testpb.TestAllExtensions_NestedMessage); got != nested {
		t.Errorf("InterfaceOf(non-nil *messageReflectWrapper) = %p, want %p", got, nested)
	}
	var typedNil *testpb.TestAllExtensions_NestedMessage
	if got := xt.InterfaceOf(protoreflect.ValueOfMessage(nestedMI.MessageOf(typedNil))).(*testpb.TestAllExtensions_NestedMessage); got != nil {
		t.Errorf("InterfaceOf(nil *messageReflectWrapper) = %v, want nil", got)
	}

	// Mismatched type (*messageState and non-nil/nil *messageReflectWrapper),
	// nil Message, and wrong Value kind must still panic.
	other := &testpb.TestAllTypes{}
	otherMI := other.ProtoReflect().Type().(*pimpl.MessageInfo)
	var otherNil *testpb.TestAllTypes
	mustPanic(t, "mismatched *messageState", func() {
		xt.InterfaceOf(protoreflect.ValueOfMessage(other.ProtoReflect()))
	})
	mustPanic(t, "mismatched *messageReflectWrapper", func() {
		xt.InterfaceOf(protoreflect.ValueOfMessage(otherMI.MessageOf(other)))
	})
	mustPanic(t, "mismatched nil *messageReflectWrapper", func() {
		xt.InterfaceOf(protoreflect.ValueOfMessage(otherMI.MessageOf(otherNil)))
	})
	mustPanic(t, "nil protoreflect.Message", func() {
		xt.InterfaceOf(protoreflect.ValueOfMessage(nil))
	})
	mustPanic(t, "wrong Value kind", func() {
		xt.InterfaceOf(protoreflect.ValueOfInt32(1))
	})
}
