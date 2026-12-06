# Additional Design Notes

This document contains some additional design notes and details.

Nodes in the network do not trust each other. Data must be verified when
performing or completing transfers and stores. Typically this verification
occurs by hashing the data and comparing the hash to the expected value. As
objects are stored with their hash as their ID (the content ID approach) it's
then impossible to read inconsistent data if we validate the hash at storage
time or read time (depending on the expected consistency of the store). With
this property, Hydra is similar to immutable stores such as Bittorrent.

## Code Organization

These are the types of implemented data structures:

 - block: content-ID reference graph
   - blob: split a blob of data into multiple blocks
   - file: copy-on-write file implementation using blobs
   - gc: background garbage collector for unreachable blocks
   - transform: per-block encryption and compression
 - bucket: grouping of blocks in storage volume(s)
 - object: reference a block in a different bucket or with different
   transformation parameters
 - dex: data exchange protocols
 - git: stores a git repository with go-git
   - block: block graph implementation of git repo
 - heap: common interface for all heaps
 - kvtx: transaction-based key/value store
   - block: block-graph kvtx trees, selected by a header
     - okra: Okra Merkle B-tree
     - iavl: immutable AVL tree
   - cayley: graph database implementation
   - fibheap: Fibonacci priority heap
   - hidalgo: translates hidalgo interfaces to kvtx
   - iterator: consistent sorted iteration polyfill
   - kvtest: test for all kvtx stores
   - prefixer: prepend a prefix to keys
   - txcache: buffer changes in memory before committing transaction
   - vlogger: log all actions to a logger handle
 - s4db: single-file embedded key/value engine, the native default store
 - sql: contains all SQL implementations
   - mysql: mysql-compatible protocol (based on go-mysql-server)
   - sqlite-node, sqlite-rpc, sqlite-wasm: SQLite drivers and bridges
 - unixfs: unix filesystem using the block-graph file + blob store
   - block: filesystem tree block graph implementation
 - volume: management of a storage backend
   - s4db, bolt, sqlite, redis: native and remote key/value backends
   - browser, idb: OPFS and IndexedDB backends for the web browser
 - world: graph database of object references w/ multi-source compositing
   - block: block graph implementation of world graph

Each of the top-level directories contains a declaration of a data structure
interface, with higher-level data structures implemented on top of the declared
data structure in sub-directories.

## Volume

A "Volume" is storage space in the form of memory, disk, or networked stores.
Each Volume is assigned a generated public/private keypair. Each Volume's
storage capacity, transfer rate, node association, identity, active transfers,
and other properties are tracked by the "Volume Controller." Requests to
manipulate data are interpreted and executed by the volume controller.

## Data Structures Pattern

The general pattern used for the data structures (i.e. git, world, mySQL):

 - State: underlying storage read/write of data.
 - Tx: transactional interface on top of the State.
 - Engine: has NewTransaction call to create Tx objects.
 - EngineState: implements State on top of Engine (auto-manage Txs).
 
The interfaces for the above are defined in the root package, and the
block-graph bindings are implemented in a "block" sub-package. The "engine" is
usually then implemented in the "block/engine" sub-package as a controller.

## Data consistency

Hydra implements a Write-Only-Read-Many model (WORM): a Block, once created, is
immutable. Blocks are referenced by their hash, using content identifiers. This
property allows the data to be efficiently transported through p2p networks such
as BitTorrent. Once a Block is created, it cannot be guaranteed that the Block
will ever cease to exist in the network, although policies can be adjusted to
trigger garbage collection of data.

## Block

A "Block" is a binary blob of arbitrary size. The underlying storage engine
works in terms of the basic Block primitive. Blocks can be encoded using any
encoding and/or compression algorithms. Blocks are hashed at storage time and
that hash is used as a content ID for the Block.

### Naming

Hydra is a content-identified data store, using unique properties of data
(hashes) to uniquely identify and name objects. No attempt is made to map
between human readable filenames and objects. The "unixfs" component implements
a FUSE-mountable unix filesystem on top of the Block store.

### Object

An Object is a set of blocks connected together with references to form a
persistent structure. Objects can point to other objects, forming a Directed
Acyclic Graph of references.

Objects are immutable once stored or referenced by a pointer. Modifying an
object requires creating a new object with the modifications applied. This also
requires that all objects pointing to the object be re-created with updated
pointers, and so-on, forming a Directed Acyclic Graph (DAG) of pointers.

Hydra has facilities for tracking modifications to object structures and
recursively applying changes to references through a DAG. These facilities also
include the ability to declare a set of transformations to be applied to each
block in a structure before writing or reading to/from storage. The
transformation structure can be used to implement at-rest encryption, as well as
any other data management approaches.

## Bucket

A "Bucket" is a collection of Block with associated configuration. Block objects
are placed into Buckets, and the Volume subsystem manages storing the Blocks
inside the Buckets in storage space. Buckets provide a logical container for
blocks within volumes and optional lookup behavior across volumes.

### Configuration

Bucket configurations have a revision ID. Newer revision IDs always take
precedence over older revision IDs.

Attached volume controllers can be instructed to ingest new bucket
configurations via a directive. Additionally, running volume controllers can be
queried for the state of a particular bucket. Each volume controller will attach
a bucket state object to these directives after processing the directive intent.

The volume controllers only validate the data in the configuration and the
property that greater revision numbers take precedence. It is up to other
abstraction layers - directives and controllers - to manage acquiring and
validating incoming bucket configurations.

### Lookup

The bucket configuration can specify a "lookup controller" to load to service
these requests on-demand, which enables full per-bucket customization of
behavior and dynamic behavior loading at runtime. The Hydra node-local
controller is responsible for servicing bucket lookup requests. A "Lookup" is
any request that targets a bucket across multiple local or remote volumes.

### Bucket Writes

Bucket writes mutate the active block, object, and GC storage state directly.
The core volume controller does not own a generic bucket queue subsystem.
Replication, synchronization, cleanup, and repair policies belong to the
higher-level controller that understands the domain-specific work.

#### Example: volume startup sequence

This sequence is used for a normal bucket write:

 1. The volume `V_1` is mounted and publishes readiness after its active stores,
    peer identity, optional block-store overlay, bucket handles, and GC sweep are
    initialized.
 2. Data is requested to be written into bucket `B_1`. The bucket configuration
    is loaded from the volume, if not already cached in memory.
 3. Data is written into bucket `B_1` in volume.

This is provided in the common "Volume Controller" implementation.

## Storage engine: s4db

The `s4db` package is a single-file embedded key/value engine and the default
store for native Volumes: Bldr's native storage (`bldr/storage/native/s4db.go`
from the repository root) stores each Volume in one s4db file, and the
`bldr_sqlite` build tag selects SQLite instead. Browser
builds use the OPFS and IndexedDB backends in `volume/browser` and `volume/idb`.

Each commit appends one record to a log inside the file and shares one durable
flush with the commits beside it. A background flush writes the memtable as one
sorted run, background merges keep each key in a handful of runs, and a cleaner
evacuates value chunks whose live fraction fell. One process opens the file
writable; other processes open it read-only and tail the log. The package doc
in `s4db/db.go` states the full contract, and TLA+ models such as
`s4db/WriterAdmission.tla` and `s4db/OptimisticCommit.tla` check the writer
lock and commit protocol.

## Garbage collection

Writers never delete blocks in place. The `block/gc` package reclaims the
blocks of a Volume that no held named root reaches. Writes append holder
changes to up and down logs (`block/gc/land.go`); the `Collector`
(`block/gc/collector.go`) later nets those logs into per-block counts and frees
a block only after its count reaches zero and ripens. Freeing a block releases
its children in the same transaction, so a crash leaves their releases owed,
never lost.

The collector is internal upkeep and never blocks user writes. It runs in short
transactions sized to a time slice, and the store admits a waiting writer
before the collector's next transaction, so a pass stops at the next block or
page once a writer waits. When unsure, it keeps the block. The `Frees` option
turns freeing on; with it off, the collector still nets its logs so counts stay
current. TLA+ models beside the code (`block/gc/Liveness.tla`,
`block/gc/Settle.tla`, `block/gc/Adopt.tla`) check these invariants.

## Replication and synchronization

Replication and synchronization policy is owned by higher-level controllers that
understand the domain they synchronize. Replication directives specify where data
should be stored in precise or general terms to be interpreted by those owners.

## Fault detection

Fault detection belongs to the transfer, provider, replication, or cloud owner
that can interpret the failed operation and choose a recovery policy. The core
volume layer exposes storage primitives and does not infer data restoration
work.

## Kvtx: Key-value Transactions

The "kvtx/block" package implements kvtx over several block-graph key/value
structures. A header (`KVImplType` in `kvtx/block/kvtx.proto`) records which
structure a tree uses, so readers open any of them:

 - Okra Merkle B-tree (`kvtx/block/okra/`): a deterministic, content-addressed
   Merkle tree whose packed pages hold several tree levels per block, with an
   inline variant that packs small values into its pages. The same keys and
   values always produce the same root hash, however they were written.
 - IAVL tree (`kvtx/block/iavl/`): the immutable AVL tree.

`DefaultKeyValueStoreImplForWorkload` in `kvtx/block/kvtx.go` chooses the
structure for a new tree from its workload: graph prefix-read workloads, such as
the World block store (`world/block/world-format.go`), use inline Okra, and
other workloads use
`DefaultKeyValueStoreImpl`, currently the IAVL tree.

The "kvtx/txcache" package buffers changes in memory as a compatibility shim for
stores which do not implement the commit/discard transaction mechanics.

Many other structures are implemented on top of the kvtx interfaces.

## World Graph

The Hydra "World Graph" is a key/value store coupled with a graph database. It
has an optional 2-dimensional changelog linked-list, containing a bloom filter
to quickly determine which keys were affected and filter unnecessary entries.

Multiple implementations are available, including a block-graph p2p DAG using
Cayley Graph and a configurable key/value store (see: kvtx).

## SQL Implementation

The MySQL-compatible implementation under `sql/mysql` uses the `go-mysql-server`
project mapped to a block DAG data structure. Msgpack is used to encode field
type information, and Blobs are used to chunk & store larger values.
