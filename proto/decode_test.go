// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package proto_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/internal/protobuild"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/testing/protopack"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/durationpb"

	testpb "google.golang.org/protobuf/internal/testprotos/test"
	test3pb "google.golang.org/protobuf/internal/testprotos/test3"
	testeditionspb "google.golang.org/protobuf/internal/testprotos/testeditions"
)

func TestDecode(t *testing.T) {
	for _, test := range testValidMessages {
		if len(test.decodeTo) == 0 {
			t.Errorf("%v: no test message types", test.desc)
		}
		for _, want := range test.decodeTo {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, want), func(t *testing.T) {
				opts := test.unmarshalOptions
				opts.AllowPartial = test.partial
				wire := append(([]byte)(nil), test.wire...)
				got := reflect.New(reflect.TypeOf(want).Elem()).Interface().(proto.Message)
				if err := opts.Unmarshal(wire, got); err != nil {
					t.Errorf("Unmarshal error: %v\nMessage:\n%v", err, prototext.Format(want))
					return
				}

				// Aliasing check: Unmarshal shouldn't modify the original wire
				// bytes, and modifying the original wire bytes shouldn't affect
				// the unmarshaled message.
				if !bytes.Equal(test.wire, wire) {
					t.Errorf("Unmarshal unexpectedly modified its input")
				}
				for i := range wire {
					wire[i] = 0
				}
				if !proto.Equal(got, want) && got.ProtoReflect().IsValid() && want.ProtoReflect().IsValid() {
					t.Errorf("Unmarshal returned unexpected result; got:\n%v\nwant:\n%v", prototext.Format(got), prototext.Format(want))
				}
			})
		}
	}
}

func TestDecodeRequiredFieldChecks(t *testing.T) {
	for _, test := range testValidMessages {
		if !test.partial {
			continue
		}
		for _, m := range test.decodeTo {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, m), func(t *testing.T) {
				opts := test.unmarshalOptions
				opts.AllowPartial = false
				got := reflect.New(reflect.TypeOf(m).Elem()).Interface().(proto.Message)
				if err := proto.Unmarshal(test.wire, got); err == nil {
					t.Fatalf("Unmarshal succeeded (want error)\nMessage:\n%v", prototext.Format(got))
				}
			})
		}
	}
}

func TestDecodeInvalidMessages(t *testing.T) {
	for _, test := range testInvalidMessages {
		if len(test.decodeTo) == 0 {
			t.Errorf("%v: no test message types", test.desc)
		}
		for _, want := range test.decodeTo {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, want), func(t *testing.T) {
				opts := test.unmarshalOptions
				opts.AllowPartial = test.partial
				got := want.ProtoReflect().New().Interface()
				if err := opts.Unmarshal(test.wire, got); err == nil {
					t.Errorf("Unmarshal unexpectedly succeeded\ninput bytes: [%x]\nMessage:\n%v", test.wire, prototext.Format(got))
				} else if !errors.Is(err, proto.Error) {
					t.Errorf("Unmarshal error is not a proto.Error: %v", err)
				}
			})
		}
	}
}

func TestDecodeZeroLengthBytes(t *testing.T) {
	// Verify that proto3 bytes fields don't give the mistaken
	// impression that they preserve presence.
	wire := protopack.Message{
		protopack.Tag{94, protopack.BytesType}, protopack.Bytes(nil),
	}.Marshal()
	m := &test3pb.TestAllTypes{}
	if err := proto.Unmarshal(wire, m); err != nil {
		t.Fatal(err)
	}
	if m.OptionalBytes != nil {
		t.Errorf("unmarshal zero-length proto3 bytes field: got %v, want nil", m.OptionalBytes)
	}
}

func TestDecodeOneofNilWrapper(t *testing.T) {
	wire := protopack.Message{
		protopack.Tag{111, protopack.VarintType}, protopack.Varint(1111),
	}.Marshal()
	m := &testpb.TestAllTypes{OneofField: (*testpb.TestAllTypes_OneofUint32)(nil)}
	if err := proto.Unmarshal(wire, m); err != nil {
		t.Fatal(err)
	}
	if got := m.GetOneofUint32(); got != 1111 {
		t.Errorf("GetOneofUint32() = %v, want %v", got, 1111)
	}
}

func TestDecodeEmptyBytes(t *testing.T) {
	// There's really nothing wrong with a nil entry in a [][]byte,
	// but we take care to produce non-nil []bytes for zero-length
	// byte strings, so test for it.
	m := &testpb.TestAllTypes{}
	b := protopack.Message{
		protopack.Tag{45, protopack.BytesType}, protopack.Bytes(nil),
	}.Marshal()
	if err := proto.Unmarshal(b, m); err != nil {
		t.Fatal(err)
	}
	if m.RepeatedBytes[0] == nil {
		t.Errorf("unmarshaling repeated bytes field containing zero-length value: Got nil bytes, want non-nil")
	}
}
func TestDecodeOneofIncompatibleWireType(t *testing.T) {
	// Tag 111 is OneofUint32 (VarintType).
	// Pass it as BytesType (LengthDelimited).
	wire := protopack.Message{
		protopack.Tag{111, protopack.BytesType}, protopack.Bytes([]byte("bad")),
	}.Marshal()

	m := &testpb.TestAllTypes{}
	if err := proto.Unmarshal(wire, m); err != nil {
		t.Fatal(err)
	}

	// The oneof field should be unset (nil).
	if m.OneofField != nil {
		t.Errorf("OneofField is non-nil, want nil. Got type: %T", m.OneofField)
	}

	// The data should be in unknown fields.
	if len(m.ProtoReflect().GetUnknown()) == 0 {
		t.Error("Expected unknown fields, got none")
	}
}

func TestDecodeMapKeyIncompatibleWireType(t *testing.T) {
	// Each map entry has a valid key followed by a second key field with an
	// incompatible wire type, which must be skipped without discarding the
	// valid key. Dynamic messages exercise the reflection-based unmarshaler.
	tests := []struct {
		desc string
		want protobuild.Message
		wire []byte
	}{
		{
			desc: "int32 key then bytes",
			want: protobuild.Message{
				"map_int32_int32": map[int32]int32{1056: 1156},
			},
			wire: protopack.Message{
				protopack.Tag{Number: 56, Type: protopack.BytesType}, protopack.LengthPrefix(protopack.Message{
					protopack.Tag{Number: 1, Type: protopack.VarintType}, protopack.Varint(1056),
					protopack.Tag{Number: 1, Type: protopack.BytesType}, protopack.Bytes(nil),
					protopack.Tag{Number: 2, Type: protopack.VarintType}, protopack.Varint(1156),
				}),
			}.Marshal(),
		},
		{
			desc: "string key then varint",
			want: protobuild.Message{
				"map_string_string": map[string]string{"69.1.key": "69.1.val"},
			},
			wire: protopack.Message{
				protopack.Tag{Number: 69, Type: protopack.BytesType}, protopack.LengthPrefix(protopack.Message{
					protopack.Tag{Number: 1, Type: protopack.BytesType}, protopack.String("69.1.key"),
					protopack.Tag{Number: 1, Type: protopack.VarintType}, protopack.Varint(0),
					protopack.Tag{Number: 2, Type: protopack.BytesType}, protopack.String("69.1.val"),
				}),
			}.Marshal(),
		},
		{
			desc: "string key then group",
			want: protobuild.Message{
				"map_string_nested_message": map[string]protobuild.Message{
					"71.1.key": {"a": 1171},
				},
			},
			wire: protopack.Message{
				protopack.Tag{Number: 71, Type: protopack.BytesType}, protopack.LengthPrefix(protopack.Message{
					protopack.Tag{Number: 1, Type: protopack.BytesType}, protopack.String("71.1.key"),
					protopack.Tag{Number: 1, Type: protopack.StartGroupType},
					protopack.Tag{Number: 1, Type: protopack.EndGroupType},
					protopack.Tag{Number: 2, Type: protopack.BytesType}, protopack.LengthPrefix(protopack.Message{
						protopack.Tag{Number: 1, Type: protopack.VarintType}, protopack.Varint(1171),
					}),
				}),
			}.Marshal(),
		},
	}
	for _, test := range tests {
		for _, want := range makeMessages(test.want, &testpb.TestAllTypes{}, &test3pb.TestAllTypes{}, &testeditionspb.TestAllTypes{}) {
			t.Run(fmt.Sprintf("%s (%T)", test.desc, want), func(t *testing.T) {
				for _, got := range []proto.Message{
					want.ProtoReflect().New().Interface(),
					dynamicpb.NewMessage(want.ProtoReflect().Descriptor()),
				} {
					if err := proto.Unmarshal(test.wire, got); err != nil {
						t.Errorf("Unmarshal into %T error: %v", got, err)
						continue
					}
					if !proto.Equal(got, want) {
						t.Errorf("Unmarshal into %T returned unexpected result; got:\n%v\nwant:\n%v", got, prototext.Format(got), prototext.Format(want))
					}
				}
			})
		}
	}
}

func build(m proto.Message, opts ...buildOpt) proto.Message {
	for _, opt := range opts {
		opt(m)
	}
	return m
}

type buildOpt func(proto.Message)

func unknown(raw protoreflect.RawFields) buildOpt {
	return func(m proto.Message) {
		m.ProtoReflect().SetUnknown(raw)
	}
}

func extend(desc protoreflect.ExtensionType, value any) buildOpt {
	return func(m proto.Message) {
		proto.SetExtension(m, desc, value)
	}
}

// This example illustrates how to unmarshal (decode) wire format encoding into
// a Protobuf message.
func ExampleUnmarshal() {
	// This is the wire format encoding produced by the Marshal example.
	// Typically you would read from the network, from disk, etc.
	b := []byte{0x10, 0x7d}

	var dur durationpb.Duration
	if err := proto.Unmarshal(b, &dur); err != nil {
		panic(err)
	}

	fmt.Printf("Protobuf wire format decoded to duration %v\n", dur.AsDuration())

	// Output: Protobuf wire format decoded to duration 125ns
}
