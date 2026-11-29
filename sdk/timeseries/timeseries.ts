import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'

import type {
  WatchSegmentsRequest,
  WatchSegmentsResponse,
} from './timeseries.pb.js'
import { TimeSeriesResourceServiceClient } from './timeseries_srpc.pb.js'

/** TimeSeriesTypeID is the World type of a timeseries object. */
export const TimeSeriesTypeID = 'timeseries'

/** TimeSeriesHandle reads one timeseries object through its Resource. */
export class TimeSeriesHandle extends Resource {
  private readonly service: TimeSeriesResourceServiceClient

  /** constructor retains the supplied Resource reference until release. */
  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new TimeSeriesResourceServiceClient(resourceRef.client)
  }

  /**
   * watchSegments streams the selected series' stored segments from the
   * request's min time, then the segments each later commit stores. A
   * compaction may resend samples, so keep only those later than a series'
   * latest.
   */
  watchSegments(
    request: WatchSegmentsRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSegmentsResponse> {
    return this.service.WatchSegments(request, abortSignal)
  }
}
