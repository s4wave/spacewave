import { describe, expect, it } from 'vitest'

import {
  channelTitle,
  chatFailure,
  errorText,
  messageBody,
  messageTime,
  replyPreview,
  senderLabel,
  sentence,
} from './chat-copy.js'

describe('chat copy', () => {
  it('leads a failure with what did not happen', () => {
    expect(
      chatFailure("Couldn't send your message", new Error('offline')),
    ).toBe("Couldn't send your message: offline")
    expect(errorText(undefined)).toBe('Something went wrong.')
    expect(errorText('busy')).toBe('busy')
  })

  it('ends a sentence once', () => {
    expect(sentence('offline')).toBe('offline.')
    expect(sentence('Something went wrong.')).toBe('Something went wrong.')
  })

  it('names a channel and a sender plainly', () => {
    expect(channelTitle('  ')).toBe('Channel')
    expect(channelTitle('General')).toBe('General')
    expect(senderLabel('')).toBe('Unknown sender')
    expect(senderLabel('peer-short')).toBe('peer-short')
    expect(senderLabel('peer-123456789012345')).toBe('peer-12…12345')
  })

  it('says why a message has no text', () => {
    expect(messageBody({ text: 'hi' })).toEqual({ text: 'hi', muted: false })
    expect(messageBody({ text: 'hi', redactedByKey: 'm/2' }).text).toBe(
      'This message was removed.',
    )
    expect(
      messageBody({
        content: { content: { case: 'ciphertext', value: {} } },
      }).text,
    ).toBe("Encrypted message you can't read here.")
    expect(messageBody({}).text).toBe('Empty message.')
  })

  it('previews the message a reply answers', () => {
    expect(replyPreview(undefined)).toBe('Reply to an earlier message')
    expect(replyPreview({ senderPeerId: 'peer-a', text: 'hello' })).toBe(
      'Reply to peer-a: hello',
    )
  })

  it('adds the date to a time from another day', () => {
    const now = new Date(2026, 7, 11, 18, 0)
    const today = messageTime(new Date(2026, 7, 11, 9, 5), now)
    const earlier = messageTime(new Date(2026, 7, 9, 9, 5), now)
    expect(today).not.toBe('')
    expect(earlier.length).toBeGreaterThan(today.length)
    expect(messageTime(undefined, now)).toBe('')
  })
})
