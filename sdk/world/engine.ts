import { ObjectRef } from '@go/github.com/s4wave/spacewave/db/bucket/bucket.pb.js'
import { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import { SharedStreams } from '@aptre/bldr-sdk/resource/shared-streams.js'
import {
  EngineResourceService,
  EngineResourceServiceClient,
  WatchWorldStateResourceService,
  WatchWorldStateResourceServiceClient,
  TypedObjectResourceServiceClient,
} from './world_srpc.pb.js'
import {
  type SearchObjectsWithTypeResponse,
  type WatchTypeCountsResponse,
  type WorldMutation,
} from './world.pb.js'
import { BucketLookupCursor } from '../bucket/lookup/lookup.js'
import { WorldStage } from './stage.js'
import {
  ChangeFeed,
  type ChangeFeedSubscription,
  type ChangeNames,
} from './change-feed.js'
import { throwTypedObjectError } from './typed-object-grant-retired-error.js'
import { typedErrorFromCodes } from './errors.js'
import { KNOWN_ERROR_CODE } from './known-error-code.js'
import {
  Tx,
  WorldStateResource,
  type TypedObjectAccess,
} from './world-state.js'

// Engine is the top-level resource for the World data structure.
// Engine implements a transactional world state container.
// Provides:
// - NewTransaction(ctx, write bool) (Tx, error)
// - WorldStorage for bucket cursor access (BuildStorageCursor, AccessWorldState)
// - WorldWaitSeqno for sequence number waiting (GetSeqno, WaitSeqno)
// - WatchWorldState for reactive change tracking (via WatchWorldStateResourceService)
//
// This TypeScript implementation wraps EngineResourceService and WatchWorldStateResourceService.
export class Engine extends Resource {
  private service: EngineResourceService
  private watchService: WatchWorldStateResourceService
  // streams multicasts the keyed watches derived from this Engine.
  private readonly streams = new SharedStreams()
  // changes shares one WatchChanges stream among this Engine's subscribers.
  private readonly changes = new ChangeFeed((requests, signal) =>
    this.service.WatchChanges(requests, signal),
  )

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new EngineResourceServiceClient(resourceRef.client)
    this.watchService = new WatchWorldStateResourceServiceClient(
      resourceRef.client,
    )
  }

  // getEngineInfo returns information about the world engine.
  public async getEngineInfo(abortSignal?: AbortSignal) {
    return await this.service.GetEngineInfo({}, abortSignal)
  }

  // sync fences committed changes to the engine's durable storage.
  public async sync(abortSignal?: AbortSignal): Promise<boolean> {
    const response = await this.service.Sync({}, abortSignal)
    return response.fenced ?? false
  }

  // getWorldRootSnapshot returns the current committed World root.
  public async getWorldRootSnapshot(abortSignal?: AbortSignal) {
    return await this.service.GetWorldRootSnapshot({}, abortSignal)
  }

  // watchWorldRootSnapshots streams committed World root snapshots.
  public watchWorldRootSnapshots(abortSignal?: AbortSignal) {
    return this.service.WatchWorldRootSnapshots({}, abortSignal)
  }

  // newTransaction creates a new transaction against the world state.
  // Set write=true if the transaction will perform write operations.
  // Always call discard() when done with the transaction.
  // Read transactions retain one revision. EngineWorldState supplies live
  // reads.
  // Note: Engine might return a read-only transaction even if write=true.
  public async newTransaction(
    write: boolean,
    abortSignal?: AbortSignal,
  ): Promise<Tx> {
    const response = await this.service.NewTransaction(
      { write, knownErrorCode: KNOWN_ERROR_CODE },
      abortSignal,
    )
    const txErr = typedErrorFromCodes(
      response.errorCodes,
      response.errorMessage,
    )
    if (txErr) {
      throw txErr
    }
    return this.resourceRef.createResource(response.resourceId ?? 0, Tx, {
      readOnly: response.readOnly,
    })
  }

  /**
   * executeWorldOp accepts a complete operation through World's stale-base
   * retry owner.
   */
  public async executeWorldOp(
    opTypeId: string,
    opData: Uint8Array,
    abortSignal?: AbortSignal,
  ) {
    return this.service.ExecuteWorldOp(
      { opTypeId, opData, knownErrorCode: KNOWN_ERROR_CODE },
      abortSignal,
    )
  }

  /**
   * executeWorldBatch applies the mutations in order in one write
   * transaction, held only inside the call, and commits it. A refused
   * mutation writes nothing. The response identifies the refused mutation with
   * failedIndex and its code, and throwBatchError turns the refusal into an
   * error.
   */
  public async executeWorldBatch(
    mutations: WorldMutation[],
    abortSignal?: AbortSignal,
  ) {
    return this.service.ExecuteWorldBatch(
      { mutations, knownErrorCode: KNOWN_ERROR_CODE },
      abortSignal,
    )
  }

  // getSeqno returns the current sequence number of the world state.
  // This is also the sequence number of the most recent change.
  // The sequence number initializes at 0 for the initial world state.
  public async getSeqno(abortSignal?: AbortSignal) {
    return await this.service.GetSeqno({}, abortSignal)
  }

  // waitSeqno waits for the world state sequence number to reach or exceed the
  // specified value.
  // waitSeqno returns the seqno when the condition is reached.
  // If seqno == 0, this might return immediately unconditionally.
  public async waitSeqno(seqno: bigint, abortSignal?: AbortSignal) {
    return await this.service.WaitSeqno({ seqno }, abortSignal)
  }

  // watchTypeCounts streams the World's type counts: every count first, then
  // the counts each commit moves, with a zero count for a type whose last
  // object went.
  public watchTypeCounts(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchTypeCountsResponse> {
    return this.service.WatchTypeCounts({}, abortSignal)
  }

  // searchObjectsWithType streams the objects of a type whose key or title
  // holds the query, one page per response, from one committed snapshot.
  public searchObjectsWithType(
    typeID: string,
    query: string,
    pageSize = 0,
    abortSignal?: AbortSignal,
  ): AsyncIterable<SearchObjectsWithTypeResponse> {
    return this.service.SearchObjectsWithType(
      { typeId: typeID, query, pageSize },
      abortSignal,
    )
  }

  // buildStorageCursor builds a cursor to the world storage with an empty ref.
  // The cursor should be released independently of the Engine.
  // Be sure to call Release on the cursor when done.
  public async buildStorageCursor(
    abortSignal?: AbortSignal,
  ): Promise<BucketLookupCursor> {
    const response = await this.service.BuildStorageCursor({}, abortSignal)
    return this.resourceRef.createResource(
      response.resourceId ?? 0,
      BucketLookupCursor,
    )
  }

  // accessWorldState builds a bucket lookup cursor with an optional ref.
  // If the ref is empty, accessWorldState returns a cursor pointing to the
  // root world state.
  // The lookup cursor will be released after cb returns.
  public async accessWorldState(
    ref?: ObjectRef,
    abortSignal?: AbortSignal,
  ): Promise<BucketLookupCursor> {
    const response = await this.service.AccessWorldState({ ref }, abortSignal)
    return this.resourceRef.createResource(
      response.resourceId ?? 0,
      BucketLookupCursor,
    )
  }

  // stageWorldState opens a staging scope for writes outside a transaction.
  // Build through the stage, adopt the result in a transaction, then release
  // the stage after that transaction returns.
  public async stageWorldState(abortSignal?: AbortSignal): Promise<WorldStage> {
    const response = await this.service.StageWorldState({}, abortSignal)
    return this.resourceRef.createResource(response.resourceId ?? 0, WorldStage)
  }

  // accessTypedObject looks up an object, determines its type via graph quad,
  // and returns access to a typed resource that implements the type-specific RPC service.
  // The returned resourceId can be used with resourceRef.createRef() to access the typed resource.
  // For example, an ObjectLayout object returns access to a LayoutHost resource.
  public async accessTypedObject(
    objectKey: string,
    abortSignal?: AbortSignal,
  ): Promise<TypedObjectAccess> {
    // Acquire a typed child through this granting engine mount.
    const typedService = new TypedObjectResourceServiceClient(
      this.resourceRef.client,
    )
    const response = await typedService.AccessTypedObject(
      { objectKey },
      abortSignal,
    )

    // Restore typed acquisition failures before exposing a child reference.
    throwTypedObjectError(response, abortSignal)
    return {
      resourceId: response.resourceId ?? 0,
      typeId: response.typeId ?? '',
    }
  }

  // watchWorldState yields a read snapshot of the head, then a new one after
  // each commit that changes what was read through the latest snapshot. The
  // server records those reads, and a read made after the commit that changed
  // it still ends the wait. The caller owns each snapshot and must release it
  // once its reads are done: the server sends the next one only then, so a
  // caller that awaits the next snapshot while it holds this one waits forever.
  public async *watchWorldState(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WorldStateResource> {
    const stream = this.watchService.WatchWorldState(
      { waitForRelease: true },
      abortSignal,
    )
    for await (const response of stream) {
      yield this.resourceRef.createResource(
        response.resourceId ?? 0,
        WorldStateResource,
      )
    }
  }

  // watchChanges follows the changes referencing names after afterSeqno, over
  // the one change stream this Engine shares among its subscribers. The stream
  // sends only the changes referencing a subscriber's names, so a commit
  // referencing none of them costs this client nothing.
  public watchChanges(
    afterSeqno: bigint,
    names: ChangeNames,
    abortSignal?: AbortSignal,
  ): ChangeFeedSubscription {
    return this.changes.subscribe(afterSeqno, names, abortSignal)
  }

  // watchShared subscribes to the stream at key, opening it with open when no
  // subscriber of this Engine holds it. Every message must be a full snapshot.
  public watchShared<T>(
    key: string,
    open: (signal: AbortSignal) => AsyncIterable<T>,
    abortSignal?: AbortSignal,
  ): AsyncIterable<T> {
    return this.streams.watch(key, open, abortSignal)
  }
}
