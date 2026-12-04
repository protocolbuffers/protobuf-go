// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package proto_test

import (
	"fmt"
	"testing"

	"google.golang.org/protobuf/internal/flags"
	"google.golang.org/protobuf/internal/impl"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	piface "google.golang.org/protobuf/runtime/protoiface"
	"google.golang.org/protobuf/testing/protopack"
	"google.golang.org/protobuf/types/dynamicpb"

	"google.golang.org/protobuf/internal/testprotos/messageset/messagesetpb"
	"google.golang.org/protobuf/internal/testprotos/messageset/msetextpb"
	testpb "google.golang.org/protobuf/internal/testprotos/test"
)

// TestValidate tests the internal message validator.
//
// Despite being more properly associated with the internal/impl package,
// it is located here to take advantage of the test wire encoder/decoder inputs.

func TestValidateValid(t *testing.T) {
	for _, test := range testValidMessages {
		for _, m := range test.decodeTo {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, m), func(t *testing.T) {
				mt := m.ProtoReflect().Type()
				want := impl.ValidationValid
				if test.validationStatus != 0 {
					want = test.validationStatus
				}
				out, status := impl.Validate(mt, piface.UnmarshalInput{
					Buf:   test.wire,
					Depth: test.unmarshalOptions.RecursionLimit,
				})
				if status != want {
					t.Errorf("Validate(%x) = %v, want %v", test.wire, status, want)
				}
				if got, want := (out.Flags&piface.UnmarshalInitialized != 0), !test.partial; got != want && !test.nocheckValidInit && status == impl.ValidationValid {
					t.Errorf("Validate(%x): initialized = %v, want %v", test.wire, got, want)
				}
			})
		}
	}
}

func TestValidateInvalid(t *testing.T) {
	for _, test := range testInvalidMessages {
		for _, m := range test.decodeTo {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, m), func(t *testing.T) {
				mt := m.ProtoReflect().Type()
				_, got := impl.Validate(mt, piface.UnmarshalInput{
					Buf:   test.wire,
					Depth: test.unmarshalOptions.RecursionLimit,
				})
				want := impl.ValidationInvalid
				if got != want {
					t.Errorf("Validate(%x) = %v, want %v", test.wire, got, want)
				}
			})
		}
	}
}

func TestValidateMessageSetExtensionWithoutMessageInfo(t *testing.T) {
	if !flags.ProtoLegacy {
		t.Skip("MessageSet support disabled; not built with the protolegacy tag")
	}

	resolver := new(protoregistry.Types)
	if err := resolver.RegisterExtension(dynamicpb.NewExtensionType(msetextpb.E_Ext1_MessageSetExt1.TypeDescriptor().Descriptor())); err != nil {
		t.Fatal(err)
	}

	wire := protopack.Message{
		protopack.Tag{Number: 1, Type: protopack.StartGroupType},
		protopack.Tag{Number: 2, Type: protopack.VarintType}, protopack.Varint(1000),
		protopack.Tag{Number: 3, Type: protopack.BytesType}, protopack.LengthPrefix(protopack.Message{
			protopack.Tag{Number: 1, Type: protopack.VarintType}, protopack.Varint(10),
		}),
		protopack.Tag{Number: 1, Type: protopack.EndGroupType},
	}.Marshal()

	mt := (*messagesetpb.MessageSet)(nil).ProtoReflect().Type()
	if _, got := impl.Validate(mt, piface.UnmarshalInput{Buf: wire, Resolver: resolver}); got != impl.ValidationUnknown {
		t.Errorf("Validate(%x) = %v, want %v", wire, got, impl.ValidationUnknown)
	}
}

func TestValidateDynamicExtension(t *testing.T) {
	mt := (*testpb.TestAllExtensions)(nil).ProtoReflect().Type()
	tests := []struct {
		name string
		ext  protoreflect.ExtensionDescriptor
		want impl.ValidationStatus
	}{
		{"message", testpb.E_OptionalNestedMessage.TypeDescriptor().Descriptor(), impl.ValidationUnknown},
		{"repeated_message", testpb.E_RepeatedNestedMessage.TypeDescriptor().Descriptor(), impl.ValidationUnknown},
		{"packed_varint", testpb.E_RepeatedInt32.TypeDescriptor().Descriptor(), impl.ValidationInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolver := new(protoregistry.Types)
			if err := resolver.RegisterExtension(dynamicpb.NewExtensionType(tc.ext)); err != nil {
				t.Fatal(err)
			}
			wire := protopack.Message{
				protopack.Tag{Number: tc.ext.Number(), Type: protopack.BytesType},
				protopack.Bytes{0x80}, // truncated varint
			}.Marshal()
			if _, got := impl.Validate(mt, piface.UnmarshalInput{Buf: wire, Resolver: resolver}); got != tc.want {
				t.Errorf("Validate(%x) = %v, want %v", wire, got, tc.want)
			}
		})
	}
}
