import { LuMessageCircle } from 'react-icons/lu'

import { ChatMessage } from '@s4wave/sdk/chat/chat.pb.js'
import { ChatMessageTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import { useForgeBlock } from '@s4wave/web/forge/useForgeBlockData.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'

import { chatFailure, messageBody, messageTimeFull } from './chat-copy.js'

// ChatMessageViewer displays a Chat Message entity.
export function ChatMessageViewer({ objectState }: ObjectViewerComponentProps) {
  const resource = useForgeBlock(objectState, ChatMessageTypeID, ChatMessage)
  const message = resource.value

  return (
    <div className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-auto">
      <ViewerBar icon={<LuMessageCircle />} title="Message" />
      {resource.error ? (
        <ViewerStatus
          state="failed"
          message={chatFailure("Couldn't load this message", resource.error)}
          retry={resource.retry}
        />
      ) : resource.loading && !message ? (
        <ViewerStatus state="waiting" what="the message" rows={3} />
      ) : !message ? (
        <ViewerStatus state="empty" message="This message has no content." />
      ) : (
        <ChatMessageDetails message={message} />
      )}
    </div>
  )
}

// ChatMessageDetails lists who sent a message and when, then its body.
function ChatMessageDetails({ message }: { message: ChatMessage }) {
  const body = messageBody(message)
  return (
    <div className="viewer-inset min-w-0 flex-1 overflow-auto">
      <InfoCard>
        <FactList>
          {message.senderPeerId ? (
            <FactRow label="Sent by" value={message.senderPeerId} />
          ) : null}
          {message.author ? (
            <FactRow kind="text" label="Sent via" value={message.author} />
          ) : null}
          {message.createdAt ? (
            <FactRow
              kind="text"
              label="Sent"
              value={messageTimeFull(message.createdAt)}
              control={null}
            />
          ) : null}
          {message.replyToKey ? (
            <FactRow label="Reply to" value={message.replyToKey} />
          ) : null}
        </FactList>
        <p
          className={cn(
            'mt-3 text-sm wrap-anywhere whitespace-pre-wrap',
            body.muted ? 'text-muted-foreground italic' : 'text-foreground',
          )}
        >
          {body.text}
        </p>
      </InfoCard>
    </div>
  )
}
