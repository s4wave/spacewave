package bucket

import (
	"cmp"
	"slices"

	jsoniter "github.com/aperturerobotics/json-iterator-lite"
	"github.com/aperturerobotics/protobuf-go-lite/json"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	transform "github.com/s4wave/spacewave/db/block/transform"
)

// NewObjectRefSubBlockCtor constructs a new object ref sub-block constructor.
func NewObjectRefSubBlockCtor(r **ObjectRef) block.SubBlockCtor {
	if r == nil {
		return nil
	}
	return func(create bool) block.SubBlock {
		v := *r
		if v == nil && create {
			v = &ObjectRef{}
			*r = v
		}
		return v
	}
}

// ParseObjectRef parses an object ref string.
func ParseObjectRef(ref string) (*ObjectRef, error) {
	if ref == "" {
		return nil, nil
	}

	dat, err := b58.Decode(ref)
	if err != nil {
		return nil, err
	}
	return UnmarshalObjectRef(dat)
}

// UnmarshalObjectRef tries to unmarshal an ObjectRef from bytes.
func UnmarshalObjectRef(dat []byte) (*ObjectRef, error) {
	o := &ObjectRef{}
	if err := o.UnmarshalVT(dat); err != nil {
		return nil, err
	}
	return o, nil
}

// UnmarshalObjectRefJSON tries to unmarshal an ObjectRef from JSON.
func UnmarshalObjectRefJSON(data []byte) (*ObjectRef, error) {
	ref := &ObjectRef{}
	if err := ref.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return ref, nil
}

// IsNil returns if the object is nil.
func (o *ObjectRef) IsNil() bool {
	return o == nil
}

// ParseFromB58 parses the object ref from a base58 string.
func (o *ObjectRef) ParseFromB58(ref string) error {
	dat, err := b58.Decode(ref)
	if err != nil {
		return err
	}
	return o.UnmarshalVT(dat)
}

// Validate cursorily validates the object ref.
func (o *ObjectRef) Validate() error {
	// Validate the root ref and the conf block ref when present.
	if !o.GetRootRef().GetEmpty() {
		if err := o.GetRootRef().Validate(false); err != nil {
			return err
		}
	}
	if !o.GetTransformConfRef().GetEmpty() {
		if err := o.GetTransformConfRef().Validate(false); err != nil {
			return err
		}
	}

	// Validate the current conf, then the earlier confs and their ids.
	if len(o.GetTransformConf().GetSteps()) != 0 {
		if err := o.GetTransformConf().Validate(); err != nil {
			return err
		}
	}
	if err := transform.ValidateEarlierConfigs(o.GetTransformConfId(), o.GetEarlierTransformConfs()); err != nil {
		return err
	}
	for i, ec := range o.GetEarlierTransformConfs() {
		if len(ec.GetConf().GetSteps()) == 0 {
			continue
		}
		if err := ec.GetConf().Validate(); err != nil {
			return errors.Wrapf(err, "earlier_transform_confs[%d]", i)
		}
	}
	return nil
}

// HasTransformTable reports whether the ref names its own transform confs:
// an inline conf, a conf block, or a conf id. The root block of such a ref,
// and the transform id on its root ref, read under the ref's own confs. A
// ref without one reads under the confs of the object that holds it.
func (o *ObjectRef) HasTransformTable() bool {
	return !o.GetTransformConf().GetEmpty() ||
		!o.GetTransformConfRef().GetEmpty() ||
		o.GetTransformConfId() != 0
}

// SameTransformTable reports whether the ref's current conf id and earlier
// transform confs equal the given ones.
func (o *ObjectRef) SameTransformTable(id uint32, earlier []*transform.EarlierConfig) bool {
	return o.GetTransformConfId() == id && equalEarlierConfs(o.GetEarlierTransformConfs(), earlier)
}

// equalEarlierConfs reports whether two lists of earlier transform confs
// hold equal confs under equal ids in the same order.
func equalEarlierConfs(a, b []*transform.EarlierConfig) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].EqualVT(b[i]) {
			return false
		}
	}
	return true
}

// SwitchTransformConf returns a copy of the head ref o that writes under
// conf from now on and still reads every block o reaches. The conf o wrote
// under moves to the earlier transform confs under its id, and the root ref
// is marked with that id, so the root and every block below it decode under
// the conf they were written with until a write replaces them. conf gets the
// next unused id, or its old id when it is one of the earlier confs.
//
// It reads and writes no block: the switch costs one head ref, whatever the
// head reaches. o must carry its conf inline, since a conf block is encoded
// under the conf of the object that holds the ref.
func (o *ObjectRef) SwitchTransformConf(conf *transform.Config) (*ObjectRef, error) {
	// A conf block cannot be listed as an earlier conf of this ref.
	if !o.GetTransformConfRef().GetEmpty() {
		return nil, errors.New("switch transform conf: ref names its conf by block")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}

	// The conf o already writes under needs no switch.
	out := o.Clone()
	if out == nil {
		out = &ObjectRef{}
	}
	oldConf := out.GetTransformConf()
	if (oldConf.GetEmpty() && conf.GetEmpty()) || oldConf.EqualVT(conf) {
		return out, nil
	}

	// Name the old conf, and find the id of conf: its own when the head
	// returns to an earlier conf, and otherwise one above every id in use.
	oldID := out.GetTransformConfId()
	if oldID == 0 {
		oldID = 1
	}
	newID := oldID + 1
	earlier := make([]*transform.EarlierConfig, 0, len(out.GetEarlierTransformConfs())+1)
	var reused bool
	for _, ec := range out.GetEarlierTransformConfs() {
		if !reused && ((ec.GetConf().GetEmpty() && conf.GetEmpty()) || ec.GetConf().EqualVT(conf)) {
			newID, reused = ec.GetId(), true
			continue
		}
		if !reused && ec.GetId() >= newID {
			newID = ec.GetId() + 1
		}
		earlier = append(earlier, ec)
	}

	// List the old conf among the earlier ones, in ascending id order.
	earlier = append(earlier, &transform.EarlierConfig{Id: oldID, Conf: oldConf.Clone()})
	slices.SortFunc(earlier, func(a, b *transform.EarlierConfig) int {
		return cmp.Compare(a.GetId(), b.GetId())
	})
	out.TransformConf = conf.Clone()
	out.TransformConfId = newID
	out.EarlierTransformConfs = earlier

	// The root keeps its encoding: an unmarked root was written under the
	// old conf, and a root marked with the returning conf is now current.
	if root := out.GetRootRef(); !root.GetEmpty() {
		switch root.GetTransformId() {
		case 0:
			out.RootRef = block.WithTransformID(root, oldID)
		case newID:
			out.RootRef = block.IdentityRef(root)
		}
	}
	return out, nil
}

// WithEarlierTransformConf returns a copy of the head ref o that also reads
// blocks encoded with conf, listed under the next unused id, and still writes
// under its own conf. It returns o itself when o already lists conf. It reads
// and writes no block.
func (o *ObjectRef) WithEarlierTransformConf(conf *transform.Config) (*ObjectRef, error) {
	// A conf block cannot stand beside earlier confs of this ref.
	if !o.GetTransformConfRef().GetEmpty() {
		return nil, errors.New("add earlier transform conf: ref names its conf by block")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if o.ListsTransformConf(conf) {
		return o, nil
	}

	// Name the current conf, then list conf one above every id in use.
	out := o.Clone()
	if out == nil {
		out = &ObjectRef{}
	}
	out.TransformConfId = max(out.GetTransformConfId(), 1)
	id := out.GetTransformConfId() + 1
	if n := len(out.EarlierTransformConfs); n != 0 {
		id = max(id, out.EarlierTransformConfs[n-1].GetId()+1)
	}
	out.EarlierTransformConfs = append(out.EarlierTransformConfs, &transform.EarlierConfig{Id: id, Conf: conf.Clone()})
	return out, nil
}

// ListsTransformConf reports whether conf is the ref's inline transform conf or
// one of its earlier ones.
func (o *ObjectRef) ListsTransformConf(conf *transform.Config) bool {
	return o.GetTransformConf().EqualVT(conf) || slices.ContainsFunc(o.GetEarlierTransformConfs(), func(ec *transform.EarlierConfig) bool {
		return ec.GetConf().EqualVT(conf)
	})
}

// RemapRefTransformIDs sets the transform id of each ref of o that reads
// under the confs of the block holding o, when the ref's id is from, to the
// id to. The conf block ref always does. The root ref does unless o names its
// own transform confs, whose ids the root ref then carries. A ref is replaced
// rather than changed, so a decoded block sharing it is untouched.
func (o *ObjectRef) RemapRefTransformIDs(from, to uint32) error {
	// A missing ref holds nothing to remap.
	if o == nil {
		return nil
	}

	// The conf block is encoded as the block that holds this ref.
	if ref := o.GetTransformConfRef(); !ref.GetEmpty() && ref.GetTransformId() == from {
		o.TransformConfRef = block.WithTransformID(ref, to)
	}

	// The root is too, unless this ref names the confs it reads under.
	if o.HasTransformTable() {
		return nil
	}
	if ref := o.GetRootRef(); !ref.GetEmpty() && ref.GetTransformId() == from {
		o.RootRef = block.WithTransformID(ref, to)
	}
	return nil
}

// GetEmpty returns if the ref and transform configs are empty.
//
// NOTE: ignores if BucketId is empty.
func (o *ObjectRef) GetEmpty() bool {
	if o == nil {
		return true
	}
	return o.GetRootRef().GetEmpty() &&
		o.GetTransformConfRef().GetEmpty() &&
		o.GetTransformConf().GetEmpty()
}

// EqualsRef checks if the ref is equal to another ref.
func (o *ObjectRef) EqualsRef(ot *ObjectRef) bool {
	return o.checkEqual(ot, false)
}

// EqualsRefIgnoreRootRef checks if two refs are equal except for RootRef.
func (o *ObjectRef) EqualsRefIgnoreRootRef(ot *ObjectRef) bool {
	return o.checkEqual(ot, true)
}

// checkEqual checks equality with another ref.
func (o *ObjectRef) checkEqual(ot *ObjectRef, ignoreRootRef bool) bool {
	if o == nil && ot == nil {
		return true
	}

	switch {
	case o.GetEmpty() != ot.GetEmpty():
	case !o.GetRootRef().EqualsRef(ot.GetRootRef()) && !ignoreRootRef:
	case o.GetTransformConf().GetEmpty() != ot.GetTransformConf().GetEmpty():
	case !o.GetTransformConf().GetEmpty() && !o.GetTransformConf().EqualVT(ot.GetTransformConf()):
	case o.GetTransformConfRef().GetEmpty() != ot.GetTransformConfRef().GetEmpty():
	case !o.GetTransformConfRef().EqualsRef(ot.GetTransformConfRef()):
	case o.GetBucketId() != ot.GetBucketId():
	case !o.SameTransformTable(ot.GetTransformConfId(), ot.GetEarlierTransformConfs()):
	default:
		return true
	}

	return false
}

// Clone makes a copy of the ref.
func (o *ObjectRef) Clone() *ObjectRef {
	if o == nil {
		return nil
	}
	nref := &ObjectRef{}
	nref.CopyFrom(o)
	return nref
}

// CopyFrom copies the contents of another ObjectRef.
func (o *ObjectRef) CopyFrom(ot *ObjectRef) {
	// Copy each field, cloning the nested references.
	if o == nil || ot == nil {
		return
	}
	o.BucketId = ot.GetBucketId()
	o.RootRef = ot.GetRootRef().Clone()
	o.TransformConf = ot.GetTransformConf().Clone()
	o.TransformConfRef = ot.GetTransformConfRef().Clone()
	o.TransformConfId = ot.GetTransformConfId()
	o.EarlierTransformConfs = CloneEarlierTransformConfs(ot.GetEarlierTransformConfs())
}

// CloneEarlierTransformConfs returns a deep copy of a list of earlier
// transform confs, or nil for an empty list.
func CloneEarlierTransformConfs(earlier []*transform.EarlierConfig) []*transform.EarlierConfig {
	if len(earlier) == 0 {
		return nil
	}
	out := make([]*transform.EarlierConfig, len(earlier))
	for i, ec := range earlier {
		out[i] = ec.CloneVT()
	}
	return out
}

// MarshalString marshals the reference to a string form.
func (o *ObjectRef) MarshalString() string {
	return o.MarshalB58()
}

// MarshalB58 marshals the reference to a base58 string form.
func (o *ObjectRef) MarshalB58() string {
	// Represent an absent object reference with an empty string.
	if o == nil {
		return ""
	}

	// Encode the object reference before converting it to base58.
	dat, err := o.MarshalVT()
	if err != nil {
		return ""
	}

	return b58.Encode(dat)
}

// UnmarshalB58 unmarshals the reference from base58 string form.
func (o *ObjectRef) UnmarshalB58(ref string) error {
	// Clear the object reference before accepting a new encoded value.
	o.Reset()
	if ref == "" {
		return nil
	}

	// Decode the base58 object reference for binary unmarshaling.
	dat, err := b58.Decode(ref)
	if err != nil {
		return err
	}

	return o.UnmarshalVT(dat)
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (o *ObjectRef) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	switch id {
	case 1:
		o.RootRef = ptr
	case 3:
		o.TransformConfRef = ptr
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
// May return nil, and values may also be nil.
// Note: the returned references do not include pending references
// (in a cursor).
func (o *ObjectRef) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	m := make(map[uint32]*block.BlockRef, 2)
	// ignore root-ref if bucket id is not empty
	if len(o.GetBucketId()) == 0 {
		m[1] = o.GetRootRef()
	}
	m[3] = o.GetTransformConfRef()
	return m, nil
}

// GetHeldBlockRefs returns RootRef when BucketId is set, so a Volume holds a
// cross-bucket root for liveness without a single-bucket walker following it.
func (o *ObjectRef) GetHeldBlockRefs() (map[uint32]*block.BlockRef, error) {
	if len(o.GetBucketId()) == 0 || o.GetRootRef().GetEmpty() {
		return nil, nil
	}
	return map[uint32]*block.BlockRef{1: o.GetRootRef()}, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (o *ObjectRef) GetBlockRefCtor(id uint32) block.Ctor {
	switch id {
	case 1:
		// unknown
	case 3:
		return transform.NewTransformConfigBlock
	}
	return nil
}

// MarshalProtoJSON marshals the ObjectRef message to JSON.
func (o *ObjectRef) MarshalProtoJSON(s *json.MarshalState) {
	// Encode an absent object reference as JSON null.
	if o == nil {
		s.WriteNil()
		return
	}

	// Write the root ref and bucket selected for JSON output.
	s.WriteObjectStart()
	var wroteField bool
	if !o.RootRef.GetEmpty() || s.HasField("rootRef") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("rootRef")
		o.RootRef.MarshalProtoJSON(s.WithField("rootRef"))
	}
	if o.BucketId != "" || s.HasField("bucketId") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("bucketId")
		s.WriteString(o.BucketId)
	}

	// Write the current transform conf, by block or inline, and its id.
	if !o.TransformConfRef.GetEmpty() || s.HasField("transformConfRef") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("transformConfRef")
		o.TransformConfRef.MarshalProtoJSON(s.WithField("transformConfRef"))
	}
	if !o.TransformConf.GetEmpty() || s.HasField("transformConf") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("transformConf")
		o.TransformConf.MarshalProtoJSON(s.WithField("transformConf"))
	}
	if o.TransformConfId != 0 || s.HasField("transformConfId") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("transformConfId")
		s.WriteUint32(o.TransformConfId)
	}

	// Write the earlier transform confs as an array, then end the object.
	if len(o.EarlierTransformConfs) != 0 || s.HasField("earlierTransformConfs") {
		s.WriteMoreIf(&wroteField)
		s.WriteObjectField("earlierTransformConfs")
		s.WriteArrayStart()
		var wroteElement bool
		for _, ec := range o.EarlierTransformConfs {
			s.WriteMoreIf(&wroteElement)
			ec.MarshalProtoJSON(s.WithField("earlierTransformConfs"))
		}
		s.WriteArrayEnd()
	}
	s.WriteObjectEnd()
}

// MarshalJSON marshals the ObjectRef to JSON.
func (o *ObjectRef) MarshalJSON() ([]byte, error) {
	return json.DefaultMarshalerConfig.Marshal(o)
}

// UnmarshalProtoJSON unmarshals the ObjectRef message from JSON.
func (o *ObjectRef) UnmarshalProtoJSON(s *json.UnmarshalState) {
	if s.ReadNil() {
		return
	}
	if s.WhatIsNext() == jsoniter.StringValue {
		if err := o.UnmarshalB58(s.ReadString()); err != nil {
			s.SetError(err)
		}
		return
	}
	s.ReadObject(func(key string) {
		switch key {
		default:
			s.Skip() // ignore unknown field
		case "root_ref", "rootRef":
			if s.ReadNil() {
				o.RootRef = nil
				return
			}
			o.RootRef = &block.BlockRef{}
			o.RootRef.UnmarshalProtoJSON(s.WithField("root_ref", true))
		case "bucket_id", "bucketId":
			s.AddField("bucket_id")
			o.BucketId = s.ReadString()
		case "transform_conf_ref", "transformConfRef":
			if s.ReadNil() {
				o.TransformConfRef = nil
				return
			}
			o.TransformConfRef = &block.BlockRef{}
			o.TransformConfRef.UnmarshalProtoJSON(s.WithField("transform_conf_ref", true))
		case "transform_conf", "transformConf":
			if s.ReadNil() {
				o.TransformConf = nil
				return
			}
			o.TransformConf = &transform.Config{}
			o.TransformConf.UnmarshalProtoJSON(s.WithField("transform_conf", true))
		case "transform_conf_id", "transformConfId":
			s.AddField("transform_conf_id")
			o.TransformConfId = s.ReadUint32()
		case "earlier_transform_confs", "earlierTransformConfs":
			s.AddField("earlier_transform_confs")
			if s.ReadNil() {
				o.EarlierTransformConfs = nil
				return
			}
			s.ReadArray(func() {
				// Keep a null element, and append each decoded earlier conf.
				if s.ReadNil() {
					o.EarlierTransformConfs = append(o.EarlierTransformConfs, nil)
					return
				}
				ec := &transform.EarlierConfig{}
				ec.UnmarshalProtoJSON(s.WithField("earlier_transform_confs", false))
				if s.Err() != nil {
					return
				}
				o.EarlierTransformConfs = append(o.EarlierTransformConfs, ec)
			})
		}
	})
}

// UnmarshalJSON unmarshals the ObjectRef from JSON.
func (o *ObjectRef) UnmarshalJSON(b []byte) error {
	return json.DefaultUnmarshalerConfig.Unmarshal(b, o)
}

var _ block.BlockWithHeldRefs = (*ObjectRef)(nil)

var _ block.BlockWithRefTransformIDs = (*ObjectRef)(nil)

// _ is a type assertion
var (
	_ block.Block = (*ObjectRef)(nil)
	// note: only refs with zero-len bucket id are returned
	_ block.BlockWithRefs = (*ObjectRef)(nil)

	_ json.Marshaler   = (*ObjectRef)(nil)
	_ json.Unmarshaler = (*ObjectRef)(nil)
)
