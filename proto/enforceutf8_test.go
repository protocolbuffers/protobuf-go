// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package proto_test

import (
	"testing"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/testing/protopack"
	"google.golang.org/protobuf/types/dynamicpb"

	conformanceeditionspb "google.golang.org/protobuf/internal/testprotos/conformance/editions"

	"google.golang.org/protobuf/types/descriptorpb"
)

// TestEditionsExtensionUTF8 covers the generated code path, mirroring the
// Recommended.Editions.ProtobufInput.RejectInvalidUtf8.String.Extension
// conformance test.
func TestEditionsExtensionUTF8(t *testing.T) {
	wire := protopack.Message{
		protopack.Tag{Number: 133, Type: protopack.BytesType}, protopack.String("abc\xff"),
	}.Marshal()
	m := &conformanceeditionspb.TestAllTypesEdition2023{}
	if err := proto.Unmarshal(wire, m); err == nil {
		t.Errorf("Unmarshal(invalid UTF-8 in extension_string) = nil, want error")
	}

	proto.SetExtension(m, conformanceeditionspb.E_ExtensionString, "abc\xff")
	if _, err := proto.Marshal(m); err == nil {
		t.Errorf("Marshal(invalid UTF-8 in extension_string) = nil, want error")
	}
}

// TestEditionsDynamicExtensionUTF8 covers the reflection code path, where the
// extension is reached through a protoreflect.ExtensionTypeDescriptor.
func TestEditionsDynamicExtensionUTF8(t *testing.T) {
	fdp := new(descriptorpb.FileDescriptorProto)
	if err := prototext.Unmarshal([]byte(`
		name:    "editions_extension_utf8.proto"
		package: "goproto.proto.test"
		syntax:  "editions"
		edition: EDITION_2023
		message_type: [{
			name: "Extendable"
			extension_range: [{start:1 end:536870912}]
		}]
		extension: [
			{name:"verify_string" number:1 label:LABEL_OPTIONAL type:TYPE_STRING extendee:".goproto.proto.test.Extendable"},
			{name:"verify_repeated_string" number:2 label:LABEL_REPEATED type:TYPE_STRING extendee:".goproto.proto.test.Extendable"},
			{name:"none_string" number:3 label:LABEL_OPTIONAL type:TYPE_STRING extendee:".goproto.proto.test.Extendable"
			 options:{features:{utf8_validation:NONE}}}
		]
	`), fdp); err != nil {
		t.Fatal(err)
	}
	fd, err := protodesc.NewFile(fdp, nil)
	if err != nil {
		t.Fatal(err)
	}
	md := fd.Messages().Get(0)
	resolver := new(protoregistry.Types)
	for i := 0; i < fd.Extensions().Len(); i++ {
		if err := resolver.RegisterExtension(dynamicpb.NewExtensionType(fd.Extensions().Get(i))); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		name    string
		num     protopack.Number
		wantErr bool
	}{
		{name: "verify_string", num: 1, wantErr: true},
		{name: "verify_repeated_string", num: 2, wantErr: true},
		{name: "none_string", num: 3, wantErr: false},
	} {
		wire := protopack.Message{
			protopack.Tag{Number: test.num, Type: protopack.BytesType}, protopack.String("abc\xff"),
		}.Marshal()

		m := dynamicpb.NewMessage(md)
		err := proto.UnmarshalOptions{Resolver: resolver}.Unmarshal(wire, m)
		if gotErr := err != nil; gotErr != test.wantErr {
			t.Errorf("Unmarshal(invalid UTF-8 in %v) error = %v, want error presence = %v", test.name, err, test.wantErr)
			continue
		}
		if !test.wantErr {
			if _, err := proto.Marshal(m); err != nil {
				t.Errorf("Marshal(invalid UTF-8 in %v) = %v, want nil", test.name, err)
			}
		}
	}

	xt := dynamicpb.NewExtensionType(fd.Extensions().ByName("verify_string"))
	m := dynamicpb.NewMessage(md)
	m.Set(xt.TypeDescriptor(), protoreflect.ValueOfString("abc\xff"))
	if _, err := proto.Marshal(m); err == nil {
		t.Errorf("Marshal(invalid UTF-8 in verify_string) = nil, want error")
	}
}
