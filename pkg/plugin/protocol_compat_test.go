// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protobuf "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// The protocol evolves by adding fields and RPCs, never by changing or removing
// them, so a plugin built from a schema that is older or newer than the host's
// still understands everything the two have in common. These tests make that
// concrete: they derive an older and a newer schema from the published one, and
// send real messages between them and the host's generated types.

// derivedSchema returns the published schema after edit has changed it.
func derivedSchema(t *testing.T, edit func(file *descriptorpb.FileDescriptorProto)) protoreflect.FileDescriptor {
	t.Helper()
	file := protodesc.ToFileDescriptorProto(pluginProtoFile())
	edit(file)
	derived, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return derived
}

func messageProto(t *testing.T, file *descriptorpb.FileDescriptorProto, name string) *descriptorpb.DescriptorProto {
	t.Helper()
	for _, m := range file.GetMessageType() {
		if m.GetName() == name {
			return m
		}
	}
	require.FailNow(t, "message not in the schema", name)
	return nil
}

// removeField deletes a field from a message of the schema, with the map entry
// type that backs it when the field is a map.
func removeField(t *testing.T, file *descriptorpb.FileDescriptorProto, message string, number int32) {
	t.Helper()
	m := messageProto(t, file, message)
	for i, f := range m.GetField() {
		if f.GetNumber() != number {
			continue
		}
		m.Field = append(m.Field[:i], m.Field[i+1:]...)
		for j, nested := range m.GetNestedType() {
			if nested.GetOptions().GetMapEntry() && "."+file.GetPackage()+"."+message+"."+nested.GetName() == f.GetTypeName() {
				m.NestedType = append(m.NestedType[:j], m.NestedType[j+1:]...)
				break
			}
		}
		return
	}
	require.FailNow(t, "field not in the message", "%s.%d", message, number)
}

func addField(t *testing.T, file *descriptorpb.FileDescriptorProto, message string, field *descriptorpb.FieldDescriptorProto) {
	t.Helper()
	m := messageProto(t, file, message)
	m.Field = append(m.Field, field)
}

func scalarField(name string, number int32, typ descriptorpb.FieldDescriptorProto_Type, label descriptorpb.FieldDescriptorProto_Label) *descriptorpb.FieldDescriptorProto {
	return &descriptorpb.FieldDescriptorProto{Name: &name, Number: &number, Type: &typ, Label: &label, JsonName: &name}
}

// TestWireCompat_APluginBuiltFromAnOlderSchemaIgnoresWhatThisHostAdded sends a
// request this host built to a plugin built from the schema of protocol version
// 2, before version 3 added the per-execution settings
// (ExecuteProviderRequest.settings) and the solution source (SolutionMeta.source).
func TestWireCompat_APluginBuiltFromAnOlderSchemaIgnoresWhatThisHostAdded(t *testing.T) {
	t.Parallel()

	older := derivedSchema(t, func(file *descriptorpb.FileDescriptorProto) {
		removeField(t, file, "ExecuteProviderRequest", 14)
		removeField(t, file, "SolutionMeta", 7)
	})
	require.Nil(t, older.Messages().ByName("ExecuteProviderRequest").Fields().ByNumber(14), "the older schema has no per-execution settings")
	require.Nil(t, older.Messages().ByName("SolutionMeta").Fields().ByNumber(7), "and no solution source")

	client, h := newProviderHarness(t, nil)
	exerciseProviderWire(t, client)
	wire := h.log.of(wireSent, "plugin.ExecuteProviderRequest")[0].Bytes

	received := dynamicpb.NewMessage(older.Messages().ByName("ExecuteProviderRequest"))
	require.NoError(t, protobuf.Unmarshal(wire, received), "an older plugin decodes what this host sends")

	// Everything the older plugin knows about arrives as it was sent.
	assert.Equal(t, "test-provider", field(t, received, "provider_name").String())
	assert.True(t, field(t, received, "dry_run").Bool())
	assert.Equal(t, "/work", field(t, received, "working_directory").String())
	assert.Equal(t, "work", field(t, received, "auth_profile").String())
	iteration := field(t, received, "iteration_context").Message()
	assert.Equal(t, int64(2), iteration.Get(iteration.Descriptor().Fields().ByName("index")).Int())
	meta := field(t, received, "solution_metadata").Message()
	assert.Equal(t, "sol", meta.Get(meta.Descriptor().Fields().ByName("name")).String())
	assert.Equal(t, "1.2.3", meta.Get(meta.Descriptor().Fields().ByName("version")).String())

	// What it does not know about is set aside, not an error: exactly the two
	// fields this host added.
	assert.ElementsMatch(t, []string{"m#14", "m.solution_metadata#7"}, unknownFields(received, "m"))

	// Passing the message on keeps what was set aside, so a plugin that relays
	// a request does not lose fields it did not understand.
	relayed, err := protobuf.Marshal(received)
	require.NoError(t, err)
	var back proto.ExecuteProviderRequest
	require.NoError(t, protobuf.Unmarshal(relayed, &back))
	assert.Equal(t, "catalog://sol", back.GetSolutionMetadata().GetSource())
	assert.Len(t, back.GetSettings(), 1)
}

// TestWireCompat_ANewerPluginSchemaIsReadByThisHost has a plugin whose schema
// is newer than the host's answer the calls the host makes: with fields the
// host does not have, and a message it has never heard of.
func TestWireCompat_ANewerPluginSchemaIsReadByThisHost(t *testing.T) {
	t.Parallel()

	const (
		repeated = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		optional = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	)
	newer := derivedSchema(t, func(file *descriptorpb.FileDescriptorProto) {
		note := "FutureInfo"
		file.MessageType = append(file.MessageType, &descriptorpb.DescriptorProto{
			Name:  &note,
			Field: []*descriptorpb.FieldDescriptorProto{scalarField("note", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING, optional)},
		})
		addField(t, file, "ConfigureProviderResponse", scalarField("future_capabilities", 9, descriptorpb.FieldDescriptorProto_TYPE_STRING, repeated))
		info := scalarField("future_info", 10, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, optional)
		typeName := "." + file.GetPackage() + ".FutureInfo"
		info.TypeName = &typeName
		addField(t, file, "ConfigureProviderResponse", info)
		addField(t, file, "ExecuteProviderResponse", scalarField("trace_id", 50, descriptorpb.FieldDescriptorProto_TYPE_STRING, optional))
	})
	futureMessage := newer.Messages().ByName("FutureInfo")
	require.NotNil(t, futureMessage, "the newer schema has a message this host has never heard of")
	require.Nil(t, pluginProtoFile().Messages().ByName("FutureInfo"))

	t.Run("configure", func(t *testing.T) {
		t.Parallel()
		sent := dynamicpb.NewMessage(newer.Messages().ByName("ConfigureProviderResponse"))
		setField(sent, "protocol_version", protoreflect.ValueOfInt32(PluginProtocolVersion+1))
		list := sent.Mutable(sent.Descriptor().Fields().ByName("future_capabilities")).List()
		list.Append(protoreflect.ValueOfString("telepathy"))
		info := sent.Mutable(sent.Descriptor().Fields().ByName("future_info")).Message()
		setField(info, "note", protoreflect.ValueOfString("from the future"))
		wire, err := protobuf.Marshal(sent)
		require.NoError(t, err)

		var received proto.ConfigureProviderResponse
		require.NoError(t, protobuf.Unmarshal(wire, &received), "the host decodes a response from a newer schema")
		assert.Equal(t, PluginProtocolVersion+1, received.GetProtocolVersion(), "what the host knows is intact")
		assert.ElementsMatch(t, []string{"m#9", "m#10"}, unknownFields(received.ProtoReflect(), "m"))

		// And the host's own code accepts it, as it accepts any newer plugin.
		mock := &mockPluginServiceClient{configureProviderResp: &received}
		host := &GRPCClient{client: mock, peer: isolatedPeer("future", "/plugins/future")}
		require.NoError(t, host.ConfigureProvider(context.Background(), "future", ProviderConfig{}))
	})

	t.Run("execute", func(t *testing.T) {
		t.Parallel()
		sent := dynamicpb.NewMessage(newer.Messages().ByName("ExecuteProviderResponse"))
		setField(sent, "output", protoreflect.ValueOfBytes([]byte(`{"data":{"ok":true}}`)))
		setField(sent, "trace_id", protoreflect.ValueOfString("abc123"))
		wire, err := protobuf.Marshal(sent)
		require.NoError(t, err)

		var received proto.ExecuteProviderResponse
		require.NoError(t, protobuf.Unmarshal(wire, &received))
		assert.JSONEq(t, `{"data":{"ok":true}}`, string(received.GetOutput()))
		assert.Equal(t, []string{"m#50"}, unknownFields(received.ProtoReflect(), "m"))

		mock := &mockPluginServiceClient{executeProviderResp: &received}
		host := &GRPCClient{client: mock}
		out, err := host.ExecuteProvider(context.Background(), "future", map[string]any{})
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"ok": true}, out.Data)
	})
}

func setField(msg protoreflect.Message, name string, value protoreflect.Value) {
	msg.Set(msg.Descriptor().Fields().ByName(protoreflect.Name(name)), value)
}

// A request or response from a newer schema keeps its unknown fields when the
// host relays it, so a host that passes messages along does not strip them.
func TestWireCompat_UnknownFieldsSurviveARoundTripThroughTheHostTypes(t *testing.T) {
	t.Parallel()

	original := &proto.ConfigureProviderResponse{ProtocolVersion: 4}
	markUnknown(original.ProtoReflect())
	wire, err := protobuf.Marshal(original)
	require.NoError(t, err)

	var hostView proto.ConfigureProviderResponse
	require.NoError(t, protobuf.Unmarshal(wire, &hostView))
	again, err := protobuf.Marshal(&hostView)
	require.NoError(t, err)

	var final proto.ConfigureProviderResponse
	require.NoError(t, protobuf.Unmarshal(again, &final))
	assert.Equal(t, []string{"m#9000", "m#9001"}, unknownFields(final.ProtoReflect(), "m"))
}
