// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package messageset_test

import (
	"bytes"
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/internal/encoding/messageset"
	"google.golang.org/protobuf/testing/protopack"
)

func TestUnmarshal(t *testing.T) {
	wire := protopack.Message{
		protopack.Tag{Number: messageset.FieldItem, Type: protopack.StartGroupType},
		protopack.Tag{Number: messageset.FieldTypeID, Type: protopack.VarintType}, protopack.Varint(1000),
		protopack.Tag{Number: messageset.FieldMessage, Type: protopack.BytesType}, protopack.String("hello"),
		protopack.Tag{Number: messageset.FieldItem, Type: protopack.EndGroupType},
	}.Marshal()

	var gotID protowire.Number
	var gotVal []byte
	err := messageset.Unmarshal(wire, false, func(typeID protowire.Number, value []byte) error {
		gotID = typeID
		gotVal = value
		return nil
	})
	if err != nil {
		t.Fatalf("Unmarshal(valid) error = %v, want nil", err)
	}
	if gotID != 1000 || !bytes.Equal(gotVal, []byte("hello")) {
		t.Fatalf("Unmarshal(valid) = (%d, %q), want (1000, %q)", gotID, gotVal, "hello")
	}

	if err := messageset.Unmarshal([]byte{0x80}, false, func(protowire.Number, []byte) error { return nil }); err == nil {
		t.Fatalf("Unmarshal(invalid tag) error = nil, want non-nil")
	}
}

func TestUnmarshalGroup(t *testing.T) {
	item := protopack.Message{
		protopack.Tag{Number: messageset.FieldItem, Type: protopack.StartGroupType},
		protopack.Tag{Number: messageset.FieldTypeID, Type: protopack.VarintType}, protopack.Varint(1000),
		protopack.Tag{Number: messageset.FieldMessage, Type: protopack.BytesType}, protopack.String("hello"),
		protopack.Tag{Number: messageset.FieldItem, Type: protopack.EndGroupType},
	}

	t.Run("stops_at_end_group", func(t *testing.T) {
		groupBytes := protopack.Message{
			item,
			protopack.Tag{Number: 4, Type: protopack.VarintType}, protopack.Varint(99), // unknown field skipped
			protopack.Tag{Number: messageset.FieldItem, Type: protopack.StartGroupType},
			protopack.Tag{Number: messageset.FieldItem, Type: protopack.EndGroupType}, // item with missing type_id
			protopack.Tag{Number: 7, Type: protopack.EndGroupType},
		}.Marshal()
		trailing := protopack.Message{
			protopack.Tag{Number: 2, Type: protopack.VarintType}, protopack.Varint(42),
		}.Marshal()
		wire := append(append([]byte(nil), groupBytes...), trailing...)

		var calls int
		n, err := messageset.UnmarshalGroup(wire, 7, false, func(typeID protowire.Number, value []byte) error {
			calls++
			if typeID != 1000 || !bytes.Equal(value, []byte("hello")) {
				t.Errorf("got (%d, %q), want (1000, %q)", typeID, value, "hello")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("UnmarshalGroup() error = %v, want nil", err)
		}
		if n != len(groupBytes) || calls != 1 {
			t.Fatalf("UnmarshalGroup() = (n=%d, calls=%d), want (n=%d, calls=1)", n, calls, len(groupBytes))
		}
	})

	t.Run("errors", func(t *testing.T) {
		sentinel := errors.New("callback error")
		tests := []struct {
			name     string
			wire     []byte
			groupTag protowire.Number
			fn       func(protowire.Number, []byte) error
			wantErr  error
		}{
			{
				name:     "invalid_tag",
				wire:     []byte{0x80},
				groupTag: 7,
			},
			{
				name:     "unterminated_group",
				wire:     item.Marshal(),
				groupTag: 7,
			},
			{
				name: "mismatched_end_group",
				wire: protopack.Message{
					item,
					protopack.Tag{Number: 8, Type: protopack.EndGroupType},
				}.Marshal(),
				groupTag: 7,
			},
			{
				name: "truncated_item",
				wire: protopack.Message{
					protopack.Tag{Number: messageset.FieldItem, Type: protopack.StartGroupType},
				}.Marshal(),
				groupTag: 7,
			},
			{
				name:     "callback_error",
				wire:     item.Marshal(),
				groupTag: 0,
				fn:       func(protowire.Number, []byte) error { return sentinel },
				wantErr:  sentinel,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				fn := tc.fn
				if fn == nil {
					fn = func(protowire.Number, []byte) error { return nil }
				}
				n, err := messageset.UnmarshalGroup(tc.wire, tc.groupTag, false, fn)
				if err == nil {
					t.Fatalf("UnmarshalGroup() error = nil, want non-nil")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Errorf("UnmarshalGroup() error = %v, want %v", err, tc.wantErr)
				}
				if n != 0 {
					t.Errorf("UnmarshalGroup() n = %d on error, want 0", n)
				}
			})
		}
	})
}
