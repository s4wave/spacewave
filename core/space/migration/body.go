package space_migration

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
)

// bodyKeys returns the fields of a body that hold object keys, so one list
// serves inspection and rewriting. Nil means that the body references nothing.
type bodyKeys[PT any] func(body PT) []*string

// bodyPtr is a pointer to a generated message that a World object stores.
type bodyPtr[T any] interface {
	block.Ptr[T]
	// MarshalVT encodes the message.
	MarshalVT() ([]byte, error)
	// UnmarshalVT decodes the message.
	UnmarshalVT(data []byte) error
}

// connectionKeys returns both ends of a Connection.
func connectionKeys(connection *s4wave_paper.Connection) []*string {
	return []*string{&connection.DeviceObjectKey, &connection.MachineObjectKey}
}

// inspectBody builds the inspector of a body whose only references are the
// object keys that keys returns.
func inspectBody[T any, PT bodyPtr[T]](keys bodyKeys[PT]) SchemaInspector {
	return func(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
		body, err := readBody[T, PT](ctx, object)
		if err != nil {
			return nil, err
		}
		return &Inspection{References: keyReferences(keys, body)}, nil
	}
}

// rewriteBody builds the rewriter of a body whose only references are the
// object keys that keys returns.
func rewriteBody[T any, PT bodyPtr[T]](keys bodyKeys[PT]) SchemaRewriter {
	return func(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
		// Map each key in place.
		body, err := readBody[T, PT](ctx, object)
		if err != nil {
			return nil, err
		}
		if keys != nil {
			for _, key := range keys(body) {
				if *key, err = remapObjectKey(mapping, *key); err != nil {
					return nil, err
				}
			}
		}

		// Encode the body with its new references.
		data, err := body.MarshalVT()
		if err != nil {
			return nil, errors.Wrapf(err, "marshal %s payload", object.ObjectType)
		}
		return &RewriteResult{Payload: data, References: keyReferences(keys, body)}, nil
	}
}

// readBody decodes and requires the body of an object. The caller owns it.
func readBody[T any, PT bodyPtr[T]](ctx context.Context, object *ObjectDescriptor) (PT, error) {
	// Decode a copy, since the decoded-block cache shares its bodies.
	shared, err := world.LookupObjectBody[T, PT](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrapf(err, "decode %s payload", object.ObjectType)
	}
	if shared == nil {
		return nil, errors.Wrapf(ErrPayloadSchemaRefused, "%s payload is missing", object.ObjectType)
	}
	data, err := shared.MarshalVT()
	if err != nil {
		return nil, err
	}
	body := PT(new(T))
	return body, body.UnmarshalVT(data)
}

// keyReferences lists the object keys of a body that are set.
func keyReferences[PT any](keys bodyKeys[PT], body PT) []TypedReference {
	if keys == nil {
		return nil
	}
	var out []TypedReference
	for _, key := range keys(body) {
		if *key != "" {
			out = append(out, TypedReference{Kind: ReferenceObjectKey, Value: *key})
		}
	}
	return out
}
