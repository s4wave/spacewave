import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import type { ChatMessageContent } from './content/content.pb.js'
import { ChatResourceServiceClient } from './rpc/rpc_srpc.pb.js'
import type {
  ChatMessageInfo,
  GetChannelInfoResponse,
  ListMessagesResponse,
  SendMessageResponse,
  UpdateModeratorsResponse,
  UpdateReadPositionResponse,
  WatchChannelInfoResponse,
  WatchMessagesResponse,
  WatchReadPositionsResponse,
} from './rpc/rpc.pb.js'

// IChatHandle contains the ChatHandle interface.
export interface IChatHandle {
  // watchMessages streams the channel's history in index order: the whole
  // history once, then again after each change.
  watchMessages(abortSignal?: AbortSignal): AsyncIterable<ChatMessageInfo[]>

  // sendMessage sends a message to the channel.
  sendMessage(
    text: string,
    replyToKey?: string,
    abortSignal?: AbortSignal,
  ): Promise<SendMessageResponse>

  // sendContent sends typed content, such as a Matrix event carrying
  // m.mentions or a thread relation, which a text message cannot hold.
  sendContent(
    content: ChatMessageContent,
    abortSignal?: AbortSignal,
  ): Promise<SendMessageResponse>

  // updateReadPosition advances the authenticated person's read position to
  // nextIndex, the first unread history index. A threadRootKey limits the
  // advance to that thread; without one it covers the whole channel. The
  // server keeps the furthest position, so an older index changes nothing.
  updateReadPosition(
    nextIndex: bigint,
    threadRootKey?: string,
    abortSignal?: AbortSignal,
  ): Promise<UpdateReadPositionResponse>

  // watchChannelInfo streams channel metadata, then again after each change.
  watchChannelInfo(
    abortSignal?: AbortSignal,
  ): AsyncIterable<GetChannelInfoResponse>

  // updateModerators adds and removes channel moderators by person ID in one
  // change and returns the list afterward. Only a Space owner may call it.
  // Adding a listed person or removing an unlisted one changes nothing.
  updateModerators(
    add: readonly string[],
    remove: readonly string[],
    abortSignal?: AbortSignal,
  ): Promise<UpdateModeratorsResponse>

  // listMessages returns paginated messages.
  listMessages(
    beforeKey?: string,
    limit?: number,
    abortSignal?: AbortSignal,
  ): Promise<ListMessagesResponse>

  // listMessagesBefore returns up to limit messages below beforeIndex, in
  // index order, for reading a channel's history back from its end.
  listMessagesBefore(
    beforeIndex: bigint,
    limit?: number,
    abortSignal?: AbortSignal,
  ): Promise<ListMessagesResponse>

  // watchReadPositions streams the channel's read positions with the person
  // the stream reads for, then again after each change to them.
  watchReadPositions(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchReadPositionsResponse>

  // release releases the resource.
  release(): void

  // Symbol.dispose releases the resource for use with a 'using' statement.
  [Symbol.dispose](): void
}

// ChatHandle represents a handle to a chat channel resource.
// Each instance maps 1:1 to a Go ChatResource on the backend.
export class ChatHandle extends Resource implements IChatHandle {
  private service: ChatResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new ChatResourceServiceClient(resourceRef.client)
  }

  // watchMessages streams the channel's history in index order: the whole
  // history once, then again after each change.
  public async *watchMessages(
    abortSignal?: AbortSignal,
  ): AsyncIterable<ChatMessageInfo[]> {
    const stream = this.service.WatchMessages({}, abortSignal)
    let history: ChatMessageInfo[] = []
    for await (const resp of stream as AsyncIterable<WatchMessagesResponse>) {
      history = applyWatchMessages(history, resp)
      yield history
    }
  }

  // sendMessage sends a message to the channel.
  public async sendMessage(
    text: string,
    replyToKey?: string,
    abortSignal?: AbortSignal,
  ): Promise<SendMessageResponse> {
    return await this.service.SendMessage(
      { text, replyToKey: replyToKey ?? '' },
      abortSignal,
    )
  }

  // sendContent sends typed content, such as a Matrix event carrying
  // m.mentions or a thread relation, which a text message cannot hold.
  public async sendContent(
    content: ChatMessageContent,
    abortSignal?: AbortSignal,
  ): Promise<SendMessageResponse> {
    return await this.service.SendMessage({ content }, abortSignal)
  }

  // updateReadPosition advances the authenticated person's read position to
  // nextIndex, the first unread history index. A threadRootKey limits the
  // advance to that thread; without one it covers the whole channel.
  public async updateReadPosition(
    nextIndex: bigint,
    threadRootKey?: string,
    abortSignal?: AbortSignal,
  ): Promise<UpdateReadPositionResponse> {
    return await this.service.UpdateReadPosition(
      { nextIndex, threadRootKey },
      abortSignal,
    )
  }

  // watchChannelInfo streams channel metadata, then again after each change.
  public async *watchChannelInfo(
    abortSignal?: AbortSignal,
  ): AsyncIterable<GetChannelInfoResponse> {
    const stream = this.service.WatchChannelInfo({}, abortSignal)
    for await (const resp of stream as AsyncIterable<WatchChannelInfoResponse>) {
      yield resp.info ?? {}
    }
  }

  // updateModerators adds and removes channel moderators by person ID in one
  // change and returns the list afterward. Only a Space owner may call it.
  public async updateModerators(
    add: readonly string[],
    remove: readonly string[],
    abortSignal?: AbortSignal,
  ): Promise<UpdateModeratorsResponse> {
    return await this.service.UpdateModerators(
      { add: [...add], remove: [...remove] },
      abortSignal,
    )
  }

  // listMessages returns paginated messages.
  public async listMessages(
    beforeKey?: string,
    limit?: number,
    abortSignal?: AbortSignal,
  ): Promise<ListMessagesResponse> {
    return await this.service.ListMessages(
      { beforeKey: beforeKey ?? '', limit: limit ?? 0 },
      abortSignal,
    )
  }

  // listMessagesBefore returns up to limit messages below beforeIndex, in
  // index order, for reading a channel's history back from its end.
  public async listMessagesBefore(
    beforeIndex: bigint,
    limit?: number,
    abortSignal?: AbortSignal,
  ): Promise<ListMessagesResponse> {
    return await this.service.ListMessages(
      { beforeIndex, limit: limit ?? 0 },
      abortSignal,
    )
  }

  // watchReadPositions streams the channel's read positions with the person
  // the stream reads for, then again after each change to them.
  public async *watchReadPositions(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchReadPositionsResponse> {
    const stream = this.service.WatchReadPositions({}, abortSignal)
    for await (const resp of stream as AsyncIterable<WatchReadPositionsResponse>) {
      yield resp
    }
  }
}

// applyWatchMessages applies one WatchMessages batch to the history it
// follows: it drops the entries at and above the batch's from_index, which a
// replay may have reordered or dropped, then adds the batch's entries.
export function applyWatchMessages(
  history: ChatMessageInfo[],
  resp: WatchMessagesResponse,
): ChatMessageInfo[] {
  const from = resp.fromIndex ?? 0n
  const kept = history.filter((message) => (message.index ?? 0n) < from)
  return [...kept, ...(resp.messages ?? [])]
}
