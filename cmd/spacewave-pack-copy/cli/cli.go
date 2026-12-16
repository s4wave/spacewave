//go:build !js && !wasip1

// Package packcopy_cli is the pack copy command: it copies what a set of
// roots reaches from one pack store to a clean one, within a connection cap
// and a byte budget.
//
// It reads the source over SFTP or S3, finding blocks through a copy of the
// source's pack index file, and writes packs to an S3 bucket, keeping their
// index in a pack index file an owner of the clean store opens as it is. The
// proofs and byte count it remembers between runs live in one scratch file,
// so a stopped copy resumes where its last durable pack left it.
//
// An application whose stores hold World blocks without their refs sets
// Args.World, so the copy decodes each block by its World type instead of
// leaving it as a refs-unknown hole.
package packcopy_cli

import (
	"context"

	"github.com/aperturerobotics/cli"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	"github.com/s4wave/spacewave/db/bucket"
)

// World names the World roots a copy types its blocks by.
type World struct {
	// Heads returns the World roots, the head first and then the roots it
	// retains, each with its bucket and transform. The copy copies each of
	// them in addition to the --root refs.
	Heads func(ctx context.Context) ([]*bucket.ObjectRef, error)
	// RootTypes constructs the root block of each object type the
	// application stores.
	RootTypes packcopy_world.RootTypes
}

// Commands returns the copy, sample and fill-packs commands over a. A caller may add
// flags to the copy command for what its World reads.
func (a *Args) Commands() []*cli.Command {
	sample := &sampleArgs{}
	fill := &fillMeasureArgs{}
	return []*cli.Command{
		{
			Name:   "copy",
			Usage:  "run one pass, writing what no source could serve to the holes list",
			Flags:  append(a.storeFlags(), a.copyFlags()...),
			Action: a.runCopy,
		},
		{
			Name:   "sample",
			Usage:  "time block-sized reads at random places in the source's packs, writing nothing",
			Flags:  a.sampleFlags(sample),
			Action: func(*cli.Context) error { return a.runSample(sample) },
		},
		{
			Name:   "fill-packs",
			Usage:  "measure the source index's blocks a directory of fill packs holds, reading a sample through the copy's read path, writing nothing",
			Flags:  a.fillMeasureFlags(fill),
			Action: func(*cli.Context) error { return a.runFillMeasure(fill) },
		},
	}
}
