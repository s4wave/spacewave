import { LuHash, LuShield } from 'react-icons/lu'
import { useCallback, useMemo, useReducer } from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import {
  ViewerBar,
  type ViewerBarAction,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { Button } from '@s4wave/web/ui/button.js'

import { ChatHandle } from '@s4wave/sdk/chat/chat.js'
import { ChatChannelTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  listMentionPeople,
  splitTimelines,
  type ChannelTimelines,
} from './channel-timelines.js'
import {
  initialChannelViewState,
  reduceChannelView,
} from './channel-view-state.js'
import { channelTitle, chatFailure } from './chat-copy.js'
import { MessageInput } from './MessageInput.js'
import { MessageList } from './MessageList.js'
import { ModeratorsPanel } from './ModeratorsPanel.js'
import { ThreadPanel } from './ThreadPanel.js'
import { useChannelReadPositions } from './useChannelReadPositions.js'
import { useChannelSend } from './useChannelSend.js'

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

// ChatChannelContent reads one channel's name, topic, history and read
// positions, sends from its composers, opens threads and the moderators
// panel, and advances the reader's read position over what the reader saw.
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
  const receiptsResource = useStreamingResource(
    handle,
    (chat: ChatHandle, signal: AbortSignal) => chat.watchReadPositions(signal),
    [],
  )
  useObjectName(infoResource.value?.name)
  const messages = useMemo(
    () => messagesResource.value ?? [],
    [messagesResource.value],
  )

  // Split the history into the main timeline and its threads, and offer the
  // people who wrote here as mentions.
  const timelines = useMemo(() => splitTimelines(messages), [messages])
  const selfPersonId = receiptsResource.value?.personId ?? ''
  const people = useMemo(
    () => listMentionPeople(messages, selfPersonId),
    [messages, selfPersonId],
  )

  // Track the open thread, and advance the reader's read positions over
  // what the reader saw.
  const [view, dispatch] = useReducer(
    reduceChannelView,
    initialChannelViewState,
  )
  const threadRootKey = view.threadRootKey
  const openThread = threadRootKey
    ? timelines.threads.get(threadRootKey)
    : undefined
  useChannelReadPositions({
    chat: handle.value,
    view,
    dispatch,
    messages,
    openThread,
    receipts: receiptsResource.value,
  })
  const { sendToChannel, sendToThread } = useChannelSend(
    handle.value,
    threadRootKey,
    openThread,
  )

  // Route the lists' reports and the thread actions into the view.
  const handleOpenThread = useCallback(
    (rootKey: string) => dispatch({ kind: 'open-thread', rootKey }),
    [],
  )
  const handleCloseThread = useCallback(
    () => dispatch({ kind: 'close-thread' }),
    [],
  )
  const handleMainAtLatest = useCallback(
    (atLatest: boolean) => dispatch({ kind: 'main-at-latest', atLatest }),
    [],
  )
  const handleThreadAtLatest = useCallback(
    (atLatest: boolean) => dispatch({ kind: 'thread-at-latest', atLatest }),
    [],
  )

  // Offer the moderators panel, where a Space owner changes the list and
  // anyone else reads it.
  const sharing = SpaceContainerContext.useContextSafe()?.spaceSharingState
  const canManageModerators =
    sharing?.viewerRole === SOParticipantRole.SOParticipantRole_OWNER
  const moderators = infoResource.value?.moderators
  const moderatorCandidates = useMemo(
    () =>
      listModeratorCandidates(
        sharing?.participants,
        people,
        selfPersonId,
        moderators,
      ),
    [sharing?.participants, people, selfPersonId, moderators],
  )
  const chat = handle.value
  const handleUpdateModerators = useCallback(
    async (add: string[], remove: string[]) => {
      if (!chat) throw new Error('The channel is not open.')
      await chat.updateModerators(add, remove)
    },
    [chat],
  )
  const handleCloseModerators = useCallback(
    () => dispatch({ kind: 'close-moderators' }),
    [],
  )
  const barActions = useMemo<ViewerBarAction[]>(
    () => [
      {
        id: 'moderators',
        label: 'Moderators',
        icon: <LuShield />,
        iconOnly: true,
        onClick: () => dispatch({ kind: 'open-moderators' }),
      },
    ],
    [],
  )

  // A channel that didn't open explains itself before its history does.
  const failed = Boolean(handle.error || messagesResource.error)
  const loading =
    !failed &&
    (handle.loading || messagesResource.loading) &&
    messages.length === 0

  const composerDisabled = loading || failed || !handle.value

  return (
    <section
      className="bg-background-primary @container flex h-full min-h-0 w-full min-w-0 flex-col overflow-hidden"
      aria-label="Chat channel"
    >
      <ViewerBar
        icon={<LuHash />}
        title={channelTitle(infoResource.value?.name)}
        description={infoResource.value?.topic || undefined}
        actions={barActions}
      />
      {failed ? null : (
        <ChannelInfoNotice
          error={infoResource.error}
          retry={infoResource.retry}
        />
      )}
      <div className="relative flex min-h-0 min-w-0 flex-1">
        <div
          className={cn(
            'flex min-h-0 min-w-0 flex-1 flex-col',
            (threadRootKey || view.moderatorsOpen) && 'max-@3xl:invisible',
          )}
        >
          <ChannelHistory
            openError={handle.error}
            retryOpen={handle.retry}
            historyError={messagesResource.error}
            retryHistory={messagesResource.retry}
            loading={loading}
            timelines={timelines}
            openThreadKey={threadRootKey}
            onOpenThread={handleOpenThread}
            onAtLatestChange={handleMainAtLatest}
          />
          <MessageInput
            disabled={composerDisabled}
            onSend={sendToChannel}
            people={people}
          />
        </div>
        {threadRootKey ? (
          <ThreadPanel
            key={threadRootKey}
            rootKey={threadRootKey}
            root={timelines.byKey.get(threadRootKey)}
            thread={openThread}
            people={people}
            disabled={composerDisabled}
            onSend={sendToThread}
            onClose={handleCloseThread}
            onAtLatestChange={handleThreadAtLatest}
          />
        ) : null}
        {view.moderatorsOpen ? (
          <ModeratorsPanel
            moderators={moderators}
            canManage={canManageModerators}
            candidates={moderatorCandidates}
            selfPersonId={selfPersonId}
            onUpdate={handleUpdateModerators}
            onClose={handleCloseModerators}
          />
        ) : null}
      </div>
    </section>
  )
}

// listModeratorCandidates returns the people an owner may add as
// moderators: the Space's participants, the people who wrote here and the
// reader, sorted, without anyone already listed. A participant's person is
// its entity, or its peer without one, as replay binds it.
function listModeratorCandidates(
  participants: readonly { entityId?: string; peerId?: string }[] | undefined,
  people: readonly string[],
  selfPersonId: string,
  moderators: readonly string[] | undefined,
): string[] {
  const listed = new Set(moderators ?? [])
  const found = new Set<string>()
  for (const participant of participants ?? []) {
    const person = participant.entityId || participant.peerId
    if (person) found.add(person)
  }
  for (const person of people) found.add(person)
  if (selfPersonId) found.add(selfPersonId)
  return [...found].filter((person) => !listed.has(person)).sort()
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
  timelines,
  openThreadKey,
  onOpenThread,
  onAtLatestChange,
}: {
  openError: Error | null
  retryOpen: () => void
  historyError: Error | null
  retryHistory: () => void
  loading: boolean
  timelines: ChannelTimelines
  openThreadKey: string | null
  onOpenThread: (rootKey: string) => void
  onAtLatestChange: (atLatest: boolean) => void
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
  return (
    <MessageList
      messages={timelines.main}
      threads={timelines.threads}
      openThreadKey={openThreadKey}
      onOpenThread={onOpenThread}
      onAtLatestChange={onAtLatestChange}
    />
  )
}
