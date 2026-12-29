package block_transform

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

const decodedBlockCacheTransformConfigKeyPrefix = "transform:config:v1:"

// Transformer is constructed using a factory set and a configuration.
type Transformer struct {
	// steps apply in order when encoding and in reverse order when decoding.
	steps []Step
	// decodedBlockCacheTransformKey identifies the configuration to the block cache.
	decodedBlockCacheTransformKey string
	// id is the id of this transformer's conf among the confs of its head,
	// or zero for a head that never switched its conf.
	id uint32
	// set holds the confs of the head, or nil for a head that never switched
	// its conf. Every transformer of a head shares one set.
	set *transformerSet
}

// transformerSet holds the transform confs of one head: its current conf and
// the earlier confs its untouched blocks are still encoded with.
type transformerSet struct {
	// copts and fs construct the steps of each conf.
	copts controller.ConstructOpts
	fs    *StepFactorySet
	// headKey identifies the head's whole conf table to the block cache.
	headKey string
	// members holds one entry per conf id. It is not changed once built.
	members map[uint32]*transformerSetMember
}

// transformerSetMember is one conf of a head. Its transformer is constructed
// on the first read of a block that names it, so opening a head costs the
// steps of its current conf, not those of every conf it ever had.
type transformerSetMember struct {
	// conf is the transform conf.
	conf *Config
	// once guards the construction of xfrm and err.
	once sync.Once
	xfrm *Transformer
	err  error
}

// decodedBlockCacheTransformHeadKeyPrefix prefixes the cache identity of a
// transformer of a head with earlier confs.
const decodedBlockCacheTransformHeadKeyPrefix = "transform:head:v1:"

// NewTransformerSet constructs the transformer of a head whose current conf
// is c with the given id, and whose untouched blocks are encoded with the
// earlier confs. The transformer encodes and decodes with c, and resolves the
// transform id of a BlockRef to the transformer of the earlier conf the id
// names. A head with no id and no earlier confs gets the transformer
// NewTransformer returns, with its cache identity.
//
// It constructs the steps of c only. The steps of an earlier conf are
// constructed on the first read of a block that names it. The cache identity
// of each transformer covers the whole conf table and the transformer's id,
// so a block decoded under one head's table never answers another's.
func NewTransformerSet(
	copts controller.ConstructOpts,
	fs *StepFactorySet,
	c *Config,
	id uint32,
	earlier []*EarlierConfig,
) (*Transformer, error) {
	// A head that never switched its conf has one plain transformer.
	if id == 0 && len(earlier) == 0 {
		return NewTransformer(copts, fs, c)
	}
	if err := ValidateEarlierConfigs(id, earlier); err != nil {
		return nil, err
	}

	// Hash the conf table into the cache identity of the head.
	hasher := sha256.New()
	writeConf := func(confID uint32, conf *Config) error {
		// Frame each conf with its id and length, so no two tables collide.
		data, err := conf.MarshalVT()
		if err != nil {
			return err
		}
		var hdr [2 * binary.MaxVarintLen64]byte
		n := binary.PutUvarint(hdr[:], uint64(confID))
		n += binary.PutUvarint(hdr[n:], uint64(len(data)))
		_, _ = hasher.Write(hdr[:n])
		_, _ = hasher.Write(data)
		return nil
	}
	if err := writeConf(id, c); err != nil {
		return nil, err
	}
	set := &transformerSet{
		copts:   copts,
		fs:      fs,
		members: make(map[uint32]*transformerSetMember, len(earlier)+1),
	}
	for _, ec := range earlier {
		if err := writeConf(ec.GetId(), ec.GetConf()); err != nil {
			return nil, err
		}
		set.members[ec.GetId()] = &transformerSetMember{conf: ec.GetConf()}
	}
	set.headKey = decodedBlockCacheTransformHeadKeyPrefix + base64.RawStdEncoding.EncodeToString(hasher.Sum(nil))

	// Construct the current conf now, so a bad conf fails the open.
	cur := &transformerSetMember{conf: c}
	set.members[id] = cur
	return set.member(id, cur)
}

// ConfTable is a head that names its current transform conf and the earlier
// confs its untouched blocks are encoded with, such as a bucket ObjectRef.
type ConfTable interface {
	// GetTransformConf returns the current transform conf.
	GetTransformConf() *Config
	// GetTransformConfId returns the id of the current conf, or zero.
	GetTransformConfId() uint32
	// GetEarlierTransformConfs returns the earlier confs with their ids.
	GetEarlierTransformConfs() []*EarlierConfig
}

// NewTransformerForHead constructs the transformer of head as
// NewTransformerSet does, from the conf table head carries inline.
func NewTransformerForHead(copts controller.ConstructOpts, fs *StepFactorySet, head ConfTable) (*Transformer, error) {
	return NewTransformerSet(copts, fs, head.GetTransformConf(), head.GetTransformConfId(), head.GetEarlierTransformConfs())
}

// member returns the transformer of the conf m holds under id, constructing
// it on the first call.
func (s *transformerSet) member(id uint32, m *transformerSetMember) (*Transformer, error) {
	m.once.Do(func() {
		// Construct the steps of the conf.
		xfrm, err := NewTransformer(s.copts, s.fs, m.conf)
		if err != nil {
			m.err = errors.Wrapf(err, "transform conf %d", id)
			return
		}

		// Bind the transformer to the head's table under its id.
		xfrm.id, xfrm.set = id, s
		xfrm.decodedBlockCacheTransformKey = s.headKey + ":" + strconv.FormatUint(uint64(id), 10)
		m.xfrm = xfrm
	})
	return m.xfrm, m.err
}

// GetTransformID returns the id of this transformer's conf among the confs
// of its head, or zero for a head that never switched its conf.
func (t *Transformer) GetTransformID() uint32 {
	if t == nil {
		return 0
	}
	return t.id
}

// GetTransformerByID returns the transformer of the conf id names among the
// confs of this transformer's head. Zero and this transformer's own id name
// this transformer. An id the head does not list returns
// block.ErrUnknownTransformID.
func (t *Transformer) GetTransformerByID(id uint32) (block.Transformer, error) {
	// An unmarked ref and a ref naming this conf read with this transformer.
	if t == nil {
		return nil, errors.Wrapf(block.ErrUnknownTransformID, "id %d", id)
	}
	if id == 0 || id == t.id {
		return t, nil
	}

	// Any other id names an earlier or later conf of the same head.
	if t.set == nil {
		return nil, errors.Wrapf(block.ErrUnknownTransformID, "id %d", id)
	}
	m := t.set.members[id]
	if m == nil {
		return nil, errors.Wrapf(block.ErrUnknownTransformID, "id %d", id)
	}
	return t.set.member(id, m)
}

// GetTransformIDs returns the id of every conf of this transformer's head:
// its own first, then the others in ascending order.
func (t *Transformer) GetTransformIDs() []uint32 {
	// A head that never switched its conf has this conf alone.
	if t == nil || t.set == nil {
		return []uint32{t.GetTransformID()}
	}

	// List the other confs after this one, in ascending order.
	ids := make([]uint32, 0, len(t.set.members))
	for id := range t.set.members {
		if id != t.id {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Insert(ids, 0, t.id)
}

// ValidateEarlierConfigs checks the conf table of a head whose current conf
// has the given id: each earlier conf has a distinct nonzero id other than
// id, the ids ascend in list order, and a head with earlier confs has an id
// for its current conf.
func ValidateEarlierConfigs(id uint32, earlier []*EarlierConfig) error {
	// A head with earlier confs must name its current conf apart from them.
	if len(earlier) != 0 && id == 0 {
		return errors.New("transform conf id is required with earlier transform confs")
	}

	// Each earlier conf has its own id, in ascending order.
	var prev uint32
	for i, ec := range earlier {
		ecID := ec.GetId()
		if ecID == 0 {
			return errors.Errorf("earlier_transform_confs[%d]: id is required", i)
		}
		if ecID <= prev {
			return errors.Errorf("earlier_transform_confs[%d]: id %d does not ascend", i, ecID)
		}
		if ecID == id {
			return errors.Errorf("earlier_transform_confs[%d]: id %d is the current transform conf", i, ecID)
		}
		prev = ecID
	}
	return nil
}

// NewTransformer constructs a new transformer from a factory set and a config.
func NewTransformer(
	copts controller.ConstructOpts,
	fs *StepFactorySet,
	c *Config,
) (*Transformer, error) {
	// Construct each configured transform step in order.
	steps := make([]Step, len(c.GetSteps()))
	for i, s := range c.GetSteps() {
		if fs == nil {
			return nil, errors.New("no transform step factory set")
		}
		cc, tf, err := fs.UnmarshalStepConfig(s)
		if err != nil {
			return nil, errors.Wrapf(err, "step[%d]", i)
		}
		s, err := tf.Construct(cc, copts)
		if err != nil {
			return nil, errors.Wrapf(
				err,
				"step[%d]: construct",
				i,
			)
		}
		steps[i] = s
	}

	// Derive the cache identity after all steps are constructed.
	key, err := decodedBlockCacheTransformKeyForConfig(c)
	if err != nil {
		return nil, err
	}
	return &Transformer{
		steps:                         steps,
		decodedBlockCacheTransformKey: key,
	}, nil
}

// NewTransformerWithSteps constructs a new transformer with the given steps.
func NewTransformerWithSteps(steps []Step) *Transformer {
	var key string
	if len(steps) == 0 {
		key = block.DecodedBlockCacheNoTransformKey
	}
	return &Transformer{
		steps:                         steps,
		decodedBlockCacheTransformKey: key,
	}
}

// DecodedBlockCacheTransformKey returns the exact decoded-cache transform identity.
func (t *Transformer) DecodedBlockCacheTransformKey() string {
	if t == nil {
		return ""
	}
	return t.decodedBlockCacheTransformKey
}

// Authenticates reports whether a decode that returns no error proves the bytes
// were encoded with this transform's key.
func (t *Transformer) Authenticates() bool {
	// A missing transformer leaves bytes as they are.
	if t == nil {
		return false
	}

	// Any authenticating step can prove the bytes.
	for _, step := range t.steps {
		if auth, ok := step.(interface{ Authenticates() bool }); ok && auth.Authenticates() {
			return true
		}
	}
	return false
}

// ReadOnlyEncodeBlock reports whether every configured step leaves its input
// slice untouched during EncodeBlock.
func (t *Transformer) ReadOnlyEncodeBlock() bool {
	for _, step := range t.steps {
		s, ok := step.(ReadOnlyEncodeStep)
		if !ok || !s.ReadOnlyEncodeBlock() {
			return false
		}
	}
	return true
}

// EncodeBlock encodes the block according to the config.
// May reuse the same byte slice if possible.
func (t *Transformer) EncodeBlock(data []byte) ([]byte, error) {
	// Apply transforms in declaration order for encoding.
	var err error
	for _, s := range t.steps {
		data, err = s.EncodeBlock(data)
		if err != nil {
			return nil, err
		}
	}

	return data, nil
}

// DecodeBlock decodes the block according to the config.
// May reuse the same byte slice if possible.
func (t *Transformer) DecodeBlock(data []byte) ([]byte, error) {
	return t.DecodeBlockWithAlloc(data, nil)
}

// DecodeBlockWithAlloc decodes the block in reverse step order, supplying
// alloc to any step that supports caller-provided output buffers.
//
// A transformer of a head with earlier confs tries the head's other confs,
// newest first, when its own does not decode the block. A ref can name a block
// of another conf without a mark: its writer built the block and the ref under
// the conf its head had then, and the head switched before the ref landed. Only
// confs that authenticate take part, so a block never decodes under a conf that
// did not encode it. A block of this conf costs nothing more; one of another
// conf costs one refused authentication per conf tried.
func (t *Transformer) DecodeBlockWithAlloc(data []byte, alloc func(int) []byte) ([]byte, error) {
	out, err := t.decodeSteps(data, alloc)
	if err == nil || t.set == nil || !t.Authenticates() {
		return out, err
	}
	if out, ok := t.set.decodeOther(t.id, data, alloc); ok {
		return out, nil
	}
	return nil, err
}

// decodeOther decodes data under the newest conf other than id that
// authenticates it, and reports whether one did.
func (s *transformerSet) decodeOther(id uint32, data []byte, alloc func(int) []byte) ([]byte, bool) {
	for _, other := range slices.Backward(slices.Sorted(maps.Keys(s.members))) {
		if other == id {
			continue
		}
		xfrm, err := s.member(other, s.members[other])
		if err != nil || !xfrm.Authenticates() {
			continue
		}
		if out, err := xfrm.decodeSteps(data, alloc); err == nil {
			return out, true
		}
	}
	return nil, false
}

// decodeSteps decodes the block with this transformer's own conf alone.
func (t *Transformer) decodeSteps(data []byte, alloc func(int) []byte) ([]byte, error) {
	// Leave untransformed data untouched when no decode steps exist.
	if len(t.steps) == 0 {
		return data, nil
	}

	// Reverse the configured steps to restore the original block.
	type allocStep interface {
		DecodeBlockWithAlloc(data []byte, alloc func(int) []byte) ([]byte, error)
	}
	var err error
	for _, s := range slices.Backward(t.steps) {
		if as, ok := s.(allocStep); ok && alloc != nil {
			data, err = as.DecodeBlockWithAlloc(data, alloc)
		} else {
			data, err = s.DecodeBlock(data)
		}
		if err != nil {
			return nil, err
		}
	}

	return data, nil
}

func decodedBlockCacheTransformKeyForConfig(c *Config) (string, error) {
	// Use the untransformed cache identity for an empty configuration.
	if c == nil || c.GetEmpty() {
		return block.DecodedBlockCacheNoTransformKey, nil
	}

	// Serialize the transform configuration for a deterministic cache identity.
	data, err := c.MarshalVT()
	if err != nil {
		return "", err
	}

	// Hash the serialized configuration into the transform cache namespace.
	sum := sha256.Sum256(data)
	return decodedBlockCacheTransformConfigKeyPrefix + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// _ is a type assertion
var (
	_ Step                               = (*Transformer)(nil)
	_ block.Transformer                  = (*Transformer)(nil)
	_ block.ReadOnlyEncodeTransformer    = (*Transformer)(nil)
	_ block.DecodedBlockCacheTransformer = (*Transformer)(nil)
	_ block.TransformerSet               = (*Transformer)(nil)
)
