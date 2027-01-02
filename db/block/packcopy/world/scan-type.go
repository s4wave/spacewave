package packcopy_world

import (
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/sirupsen/logrus"
)

// scanType is the type of a block no constructor is known for, such as the root
// of an object whose type only a plugin registers. Its refs are read from its
// bytes. It cannot be saved.
type scanType struct {
	// xfrm decodes the stored bytes.
	xfrm block.Transformer
}

// IsScanType marks the type as one that scans.
func (*scanType) IsScanType() {}

// scan returns the scanning type of the block ref names, held by a block that
// xfrm decodes, and nil when the Typer does not scan. A block whose ref names a
// transform conf that xfrm does not list keeps its recorded list, since its bytes
// do not decode, and so do the blocks below it.
func (t *Typer) scan(xfrm block.Transformer, ref *block.BlockRef) any {
	if !t.scanUntyped {
		return nil
	}
	if resolved, err := block.ResolveRefTransformer(xfrm, ref); err != nil {
		t.count("ref names an unknown transform")
	} else {
		xfrm = resolved
	}
	return &scanType{xfrm: xfrm}
}

// scanRoot returns the scanning type of the root of head, held by a block that
// xfrm decodes: under the transform confs head carries, or those of the holder
// when it carries none.
func (t *Typer) scanRoot(head *bucket.ObjectRef, xfrm block.Transformer) any {
	// Read a root without confs of its own as any child. The Typer does not
	// fetch a conf kept in a block of its own, so that root keeps its list.
	if !t.scanUntyped || !head.HasTransformTable() || !head.GetTransformConfRef().GetEmpty() {
		return t.scan(xfrm, head.GetRootRef())
	}

	// Read any other under its own.
	own, _, err := t.headTransformer(head, head.GetRootRef())
	if err != nil {
		t.count("root with an unusable transform")
		return t.scan(xfrm, head.GetRootRef())
	}
	return &scanType{xfrm: own}
}

// scanChild returns the scanning type of a ref that kids, the scan of a block
// that xfrm decodes, found. A ref held as the root of a bucket.ObjectRef that
// carries transform confs is read under those.
func (t *Typer) scanChild(kids *refscan.Children, xfrm block.Transformer, ref *block.BlockRef) any {
	for _, data := range kids.Holders(ref) {
		head := &bucket.ObjectRef{}
		if head.UnmarshalVT(data) == nil && !head.GetTransformConf().GetEmpty() && head.Validate() == nil {
			return t.scanRoot(head, xfrm)
		}
	}
	return t.scan(xfrm, ref)
}

// decodeScan reads the refs of data, the stored bytes of a block xfrm decodes,
// by scanning them. Bytes that say nothing of the block's children, such as a
// blob's chunk, leave it the recorded list. Each child is scanned in turn.
func (t *Typer) decodeScan(xfrm block.Transformer, data []byte) packcopy.Decoded {
	// Read the children, if the bytes say anything of them.
	dec := packcopy.Decoded{ScanOnly: true, Untyped: &scanType{xfrm: xfrm}}
	kids, ok := refscan.ReadChildren(xfrm, data)
	if !ok {
		t.count("untyped block is no message")
		return dec
	}
	dec.Scan = kids

	// Scan each child under the conf its ref names.
	for _, ref := range kids.Refs {
		dec.Refs = append(dec.Refs, packcopy.TypedRef{Ref: ref, Type: t.scanChild(kids, xfrm, ref)})
	}
	return dec
}

// addScan adds to dec, the refs blk declares, what a scan of data, its decoded
// bytes, finds beside them: a ref in a field the type does not know or declare,
// and the plain digests.
func (t *Typer) addScan(dec *packcopy.Decoded, blk any, xfrm block.Transformer, data []byte) {
	// Scan the bytes.
	dec.Untyped = &scanType{xfrm: xfrm}
	declared := block.Edges{Held: dec.Held, Walk: make([]*block.BlockRef, len(dec.Refs))}
	for i, r := range dec.Refs {
		declared.Walk[i] = r.Ref
	}
	kids, ok := refscan.ReadUndeclared(blk, declared, data)
	if !ok {
		return
	}
	dec.Scan = kids

	// Add the refs the type does not declare.
	for _, ref := range kids.Refs {
		t.count("ref its block's type does not declare")
		dec.Refs = append(dec.Refs, packcopy.TypedRef{Ref: ref, Type: t.scanChild(kids, xfrm, ref)})
	}
}

// ScanTransforms finds the transforms that read the children a scan finds, as a
// Typer that scans does.
type ScanTransforms struct {
	// typer builds and keeps the transformers.
	typer *Typer
}

// NewScanTransforms returns a ScanTransforms that logs to le.
func NewScanTransforms(le *logrus.Entry) *ScanTransforms {
	return &ScanTransforms{typer: &Typer{
		le:          le,
		scanUntyped: true,
		xfrms:       make(map[string]block.Transformer),
		untyped:     make(map[string]uint64),
	}}
}

// Child returns the transform of a ref that kids, the scan of a block that xfrm
// decodes, found.
func (s *ScanTransforms) Child(kids *refscan.Children, xfrm block.Transformer, ref *block.BlockRef) block.Transformer {
	if typ, ok := s.typer.scanChild(kids, xfrm, ref).(*scanType); ok {
		return typ.xfrm
	}
	return xfrm
}

// _ checks the copy replaces a scanType by a type that decodes.
var _ packcopy.ScanType = (*scanType)(nil)
