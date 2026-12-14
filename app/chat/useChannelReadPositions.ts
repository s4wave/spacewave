import { useEffect, useMemo } from 'react'

import { useSetValueRpc } from '@aptre/bldr-react'
import type { ChatHandle } from '@s4wave/sdk/chat/chat.js'
import type {
  ChatMessageInfo,
  WatchReadPositionsResponse,
} from '@s4wave/sdk/chat/rpc/rpc.pb.js'

import {
  nextHistoryIndex,
  type ChatThreadSummary,
} from './channel-timelines.js'
import {
  isSameReadRequest,
  selectReadRequests,
  type ChannelViewEvent,
  type ChannelViewState,
  type ReadPositionRequest,
} from './channel-view-state.js'
import { usePageVisible } from './usePageVisible.js'

// ChannelReadSource is what a channel view reads and reports for its
// reader's read positions.
interface ChannelReadSource {
  // chat is the open channel, null or undefined while it opens.
  chat: ChatHandle | null | undefined
  // view is the channel view's state, which holds the watermarks.
  view: ChannelViewState
  // dispatch reports what the reader saw to the view.
  dispatch: React.Dispatch<ChannelViewEvent>
  // messages is the channel's whole history in index order.
  messages: readonly ChatMessageInfo[]
  // openThread is the open thread, undefined with none open or no replies.
  openThread: ChatThreadSummary | undefined
  // receipts is the latest read position watch report.
  receipts: WatchReadPositionsResponse | null | undefined
}

/**
 * useChannelReadPositions advances the reader's read positions over what
 * the reader saw while the page showed. The main timeline resting at its
 * newest message with no thread over it marks the whole history seen, and
 * the open thread resting at its newest reply marks its replies seen. Each
 * watermark the read position watch doesn't report yet goes out once, so a
 * re-render, a scroll or a repeated history snapshot sends nothing new; only
 * a new message moves a watermark. A failed advance retries with backoff
 * until the watermark changes or the view closes.
 */
export function useChannelReadPositions({
  chat,
  view,
  dispatch,
  messages,
  openThread,
  receipts,
}: ChannelReadSource): void {
  // Mark the main timeline seen while it shows its newest message.
  const visible = usePageVisible()
  const latest = nextHistoryIndex(messages)
  const mainShown = visible && view.mainAtLatest && view.threadRootKey === null
  useEffect(() => {
    if (!mainShown || latest === null) return
    dispatch({ kind: 'saw-main', nextIndex: latest })
  }, [dispatch, latest, mainShown])

  // Mark the open thread seen while it shows its newest reply.
  const rootKey = view.threadRootKey
  const latestReply = nextHistoryIndex(openThread?.replies ?? [])
  const threadShown = visible && view.threadAtLatest
  useEffect(() => {
    if (!threadShown || !rootKey || latestReply === null) return
    dispatch({ kind: 'saw-thread', rootKey, nextIndex: latestReply })
  }, [dispatch, latestReply, rootKey, threadShown])

  // Send each watermark the watch doesn't report yet.
  const requests = selectReadRequests(view, receipts)
  const updateReadPosition = useMemo(
    () =>
      chat
        ? (request: ReadPositionRequest, signal: AbortSignal) =>
            chat.updateReadPosition(
              request.nextIndex,
              request.threadRootKey,
              signal,
            )
        : null,
    [chat],
  )
  useSetValueRpc(updateReadPosition, requests.main, isSameReadRequest)
  useSetValueRpc(updateReadPosition, requests.thread, isSameReadRequest)
}
