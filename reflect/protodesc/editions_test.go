// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package protodesc

import (
	"testing"

	"google.golang.org/protobuf/internal/filedesc"
	"google.golang.org/protobuf/internal/genid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/gofeaturespb"
)

func TestGoFeatures_NotExpectedType(t *testing.T) {
	md := (*gofeaturespb.GoFeatures)(nil).ProtoReflect().Descriptor()
	gf := dynamicpb.NewMessage(md)
	opaque := protoreflect.ValueOfEnum(gofeaturespb.GoFeatures_API_OPAQUE.Number())
	gf.Set(md.Fields().ByNumber(genid.GoFeatures_ApiLevel_field_number), opaque)
	dynamicExt := dynamicpb.NewExtensionType(gofeaturespb.E_Go.TypeDescriptor().Descriptor())

	extFile, err := NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("test.proto"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("ext1002"),
				Number:   proto.Int32(int32(gofeaturespb.E_Go.TypeDescriptor().Number())),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
	}, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	nonMessageExt := dynamicpb.NewExtensionType(extFile.Extensions().Get(0))

	extFdProto := ToFieldDescriptorProto(gofeaturespb.E_Go.TypeDescriptor().Descriptor())
	extMsgProto := ToDescriptorProto(gofeaturespb.E_Go.TypeDescriptor().Descriptor().Message())
	extMsgProto.Field = extMsgProto.Field[:1] // remove all but first field from the message
	extFile, err = NewFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("google/protobuf/go_features.proto"),
		Package:     proto.String("pb"),
		Dependency:  []string{"google/protobuf/descriptor.proto"},
		Extension:   []*descriptorpb.FieldDescriptorProto{extFdProto},
		MessageType: []*descriptorpb.DescriptorProto{extMsgProto},
	}, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	missingFieldsExt := dynamicpb.NewExtensionType(extFile.Extensions().Get(0))
	gfMissingFields := dynamicpb.NewMessage(extFile.Messages().Get(0))
	gfPresentField := gfMissingFields.Descriptor().Fields().Get(0)
	gfMissingFields.Set(gfPresentField, gfMissingFields.NewField(gfPresentField))

	testCases := []struct {
		name string
		ext  protoreflect.ExtensionType
		val  any
	}{
		{
			name: "dynamic_message",
			ext:  dynamicExt,
			val:  gf,
		},
		{
			name: "not_a_message",
			ext:  nonMessageExt,
			val:  "abc",
		},
		{
			name: "message_missing_fields",
			ext:  missingFieldsExt,
			val:  gfMissingFields,
		},
	}
	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			featureSet := &descriptorpb.FeatureSet{}
			proto.SetExtension(featureSet, tc.ext, tc.val)

			fd := &descriptorpb.FileDescriptorProto{
				Name: proto.String("a.proto"),
				Dependency: []string{
					"google/protobuf/go_features.proto",
				},
				Edition: descriptorpb.Edition_EDITION_2023.Enum(),
				Syntax:  proto.String("editions"),
				Options: &descriptorpb.FileOptions{
					Features: featureSet,
				},
			}
			fds := &descriptorpb.FileDescriptorSet{
				File: []*descriptorpb.FileDescriptorProto{
					ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto),
					ToFileDescriptorProto(gofeaturespb.File_google_protobuf_go_features_proto),
					fd,
				},
			}
			if _, err := NewFiles(fds); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEdition2026(t *testing.T) {
	fd := &descriptorpb.FileDescriptorProto{
		Name: proto.String("test2026.proto"),
		Dependency: []string{
			"google/protobuf/go_features.proto",
		},
		Edition: descriptorpb.Edition_EDITION_2026.Enum(),
		Syntax:  proto.String("editions"),
	}
	fds := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto),
			ToFileDescriptorProto(gofeaturespb.File_google_protobuf_go_features_proto),
			fd,
		},
	}
	files, err := NewFiles(fds)
	if err != nil {
		t.Fatalf("NewFiles failed for Edition 2026: %v", err)
	}
	file, err := files.FindFileByPath("test2026.proto")
	if err != nil {
		t.Fatalf("FindFileByPath failed: %v", err)
	}
	gotProto := ToFileDescriptorProto(file)
	if gotProto.GetEdition() != descriptorpb.Edition_EDITION_2026 {
		t.Errorf("got edition %v, want %v", gotProto.GetEdition(), descriptorpb.Edition_EDITION_2026)
	}
}

func TestUnsupportedEdition(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		edition descriptorpb.Edition
	}{
		{
			name:    "testdata_unknown_edition",
			path:    "cmd/protoc-gen-go/testdata/test.proto",
			edition: descriptorpb.Edition_EDITION_UNKNOWN,
		},
		{
			name:    "testdata_unrecognized_edition",
			path:    "cmd/protoc-gen-go/testdata/test.proto",
			edition: descriptorpb.Edition_EDITION_99999_TEST_ONLY,
		},
		{
			name:    "regular_unknown_edition",
			path:    "test.proto",
			edition: descriptorpb.Edition_EDITION_UNKNOWN,
		},
		{
			name:    "regular_unrecognized_edition",
			path:    "test.proto",
			edition: descriptorpb.Edition_EDITION_99999_TEST_ONLY,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fd := &descriptorpb.FileDescriptorProto{
				Name:    proto.String(tc.path),
				Syntax:  proto.String("editions"),
				Edition: tc.edition.Enum(),
			}
			if _, err := NewFile(fd, nil); err == nil {
				t.Errorf("NewFile(%q, edition=%v) = nil error, want non-nil error", tc.path, tc.edition)
			}
		})
	}
}

func TestGetFeatureSetForUnsupportedEdition(t *testing.T) {
	for _, ed := range []filedesc.Edition{
		filedesc.EditionUnknown,
		filedesc.Edition(99999),
	} {
		if _, err := getFeatureSetFor(ed); err == nil {
			t.Errorf("getFeatureSetFor(%v) = nil error, want non-nil error", ed)
		}
	}
}
