import { LuHash } from 'react-icons/lu'
import { useCallback } from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { Button } from '@s4wave/web/ui/button.js'

import { ChatHandle } from '@s4wave/sdk/chat/chat.js'
import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { ChatChannelTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import { channelTitle, chatFailure } from './chat-copy.js'
import { MessageInput } from './MessageInput.js'
import { MessageList } from './MessageList.js'

// ChatChannelViewer displays live channel history and its composer.
export function ChatChannelViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  return (
    <ChatChannelContent
      key={objectKey}
      objectKey={objectKey}
      worldState={worldState}
    />
  )
}

// ChatChannelContent reads one channel's name, topic and history and sends
// from its composer.
function ChatChannelContent({
  objectKey,
  worldState,
}: {
  objectKey: string
  worldState: ObjectViewerComponentProps['worldState']
}) {
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    ChatHandle,
    ChatChannelTypeID,
  )
  const messagesResource = useStreamingResource(
    handle,
    (chat: ChatHandle, signal: AbortSignal) => chat.watchMessages(signal),
    [],
  )
  const infoResource = useStreamingResource(
    handle,
    (chat: ChatHandle, signal: AbortSignal) => chat.watchChannelInfo(signal),
    [],
  )
  useObjectName(infoResource.value?.name)
  const messages = messagesResource.value ?? []

  const handleSend = useCallback(
    async (text: string) => {
      const chat = handle.value
      if (!chat) throw new Error("This channel isn't open yet")
      await chat.sendMessage(text)
    },
    [handle.value],
  )

  // A channel that didn't open explains itself before its history does.
  const failed = Boolean(handle.error || messagesResource.error)
  const loading =
    !failed &&
    (handle.loading || messagesResource.loading) &&
    messages.length === 0

  return (
    <section
      className="bg-background-primary flex h-full min-h-0 w-full min-w-0 flex-col overflow-hidden"
      aria-label="Chat channel"
    >
      <ViewerBar
        icon={<LuHash />}
        title={channelTitle(infoResource.value?.name)}
        description={infoResource.value?.topic || undefined}
      />
      {failed ? null : (
        <ChannelInfoNotice
          error={infoResource.error}
          retry={infoResource.retry}
        />
      )}
      <ChannelHistory
        openError={handle.error}
        retryOpen={handle.retry}
        historyError={messagesResource.error}
        retryHistory={messagesResource.retry}
        loading={loading}
        messages={messages}
      />
      <MessageInput
        disabled={loading || failed || !handle.value}
        onSend={handleSend}
      />
    </section>
  )
}

// ChannelInfoNotice warns that the channel's name and topic didn't load,
// while its history and composer still work below.
function ChannelInfoNotice({
  error,
  retry,
}: {
  error: Error | null
  retry: () => void
}) {
  if (!error) return null
  return (
    <ViewerNotice
      testId="chat-info-failed"
      tone="warning"
      role="status"
      actions={
        <Button variant="outline" size="xs" onClick={retry}>
          Retry
        </Button>
      }
    >
      {chatFailure("Couldn't load this channel's name and topic", error)}
    </ViewerNotice>
  )
}

// ChannelHistory shows why the channel didn't open or its history didn't
// load, the history loading, or the messages.
function ChannelHistory({
  openError,
  retryOpen,
  historyError,
  retryHistory,
  loading,
  messages,
}: {
  openError: Error | null
  retryOpen: () => void
  historyError: Error | null
  retryHistory: () => void
  loading: boolean
  messages: ChatMessageInfo[]
}) {
  if (openError || historyError) {
    return (
      <div className="min-h-0 flex-1">
        <ViewerStatus
          state="failed"
          message={
            openError
              ? chatFailure("Couldn't open this channel", openError)
              : chatFailure("Couldn't load the messages", historyError)
          }
          retry={openError ? retryOpen : retryHistory}
        />
      </div>
    )
  }
  if (loading) {
    return (
      <div className="min-h-0 flex-1">
        <ViewerStatus state="waiting" what="the messages" />
      </div>
    )
  }
  return <MessageList messages={messages} />
}
