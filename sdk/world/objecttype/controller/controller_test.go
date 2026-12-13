package objecttype_controller

import (
	"context"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// stubMetadataObjectType implements both ObjectType and MetadataProvider.
type stubMetadataObjectType struct {
	objecttype.ObjectType
	meta *s4wave_objecttype_registry.ObjectTypeMetadata
}

// GetObjectTypeMetadata returns the static metadata for tests.
func (s stubMetadataObjectType) GetObjectTypeMetadata() *s4wave_objecttype_registry.ObjectTypeMetadata {
	return s.meta
}

// TestControllerResolvesBuiltinMetadata verifies LookupObjectTypeMetadata
// resolves for built-in ObjectTypes implementing MetadataProvider and returns
// nil for types without metadata.
func TestControllerResolvesBuiltinMetadata(t *testing.T) {
	// Register a built-in lookup controller with one metadata-bearing type and one plain type.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b := inmem.NewBus(directive_controller.NewController(ctx, le))
	want := &s4wave_objecttype_registry.ObjectTypeMetadata{
		DisplayName: "UnixFS",
		Ports: []*s4wave_objecttype_registry.ObjectTypePort{
			{
				Name:      "event",
				Direction: s4wave_objecttype_registry.ObjectTypePortDirection_OBJECT_TYPE_PORT_DIRECTION_OUTPUT,
				TypeId:    "activation",
			},
		},
	}
	ctrl := NewController(func(_ context.Context, typeID string) (objecttype.ObjectType, error) {
		switch typeID {
		case "unixfs/fs-node":
			return stubMetadataObjectType{
				ObjectType: objecttype.NewObjectType(typeID, nil),
				meta:       want,
			}, nil
		case "plain/type":
			return objecttype.NewObjectType(typeID, nil), nil
		default:
			return nil, nil
		}
	})
	rel, err := b.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Confirm the metadata-bearing type returns a copy with the declared event port.
	got, err := s4wave_objecttype_registry.ExLookupObjectTypeMetadata(ctx, b, "unixfs/fs-node")
	if err != nil {
		t.Fatalf("ExLookupObjectTypeMetadata(unixfs/fs-node): %v", err)
	}
	if got == nil || len(got.GetPorts()) != 1 || got.GetPorts()[0].GetName() != "event" {
		t.Fatalf("got metadata = %+v, want event output port", got)
	}

	// Confirm a built-in type without MetadataProvider returns nil without error.
	plain, err := s4wave_objecttype_registry.ExLookupObjectTypeMetadata(ctx, b, "plain/type")
	if err != nil {
		t.Fatalf("ExLookupObjectTypeMetadata(plain/type): %v", err)
	}
	if plain != nil {
		t.Fatalf("got plain metadata = %+v, want nil", plain)
	}
}

var _ bus.Bus = (*inmem.Bus)(nil)
