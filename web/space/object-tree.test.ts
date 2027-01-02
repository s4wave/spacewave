import { describe, expect, it } from 'vitest'

import {
  buildObjectTypeMetadataMap,
  deriveObjectTabTitle,
  getObjectDisplayName,
  getObjectLabel,
  isOpaqueObjectKeyId,
  keyName,
} from './object-tree.js'

const rehearsalQuestionId = '01mb9rzw5w6vxjd4ak44hbd496'
const rehearsalQuestionKey = `glados/sessions/0rprb4rqy6dtq0534c918y6d1c/questions/${rehearsalQuestionId}`

describe('keyName', () => {
  it('skips trailing segments that repeat the type', () => {
    expect(keyName('sessions/01jd8/llm-session', 'glados/llm-session')).toBe(
      '01jd8',
    )
  })

  it('names a numbered object with its owner and role', () => {
    expect(keyName('forge/task/build/pass/1', 'forge/pass')).toBe(
      'build pass 1',
    )
    expect(keyName('pass/2', 'forge/pass')).toBe('pass 2')
    expect(keyName('runs/7', 'forge/pass')).toBe('runs 7')
  })

  it('keeps a lone number', () => {
    expect(keyName('3', 'forge/pass')).toBe('3')
  })
})

describe('isOpaqueObjectKeyId', () => {
  it('matches ULIDs, prefixed ULIDs, UUIDs, and hex hashes', () => {
    // Generated opaque identifiers should be detected with or without short prefixes.
    expect(isOpaqueObjectKeyId(rehearsalQuestionId)).toBe(true)
    expect(isOpaqueObjectKeyId(`q-${rehearsalQuestionId}`)).toBe(true)
    expect(isOpaqueObjectKeyId('063ad88d-1234-5678-9abc-def012345678')).toBe(
      true,
    )
    expect(isOpaqueObjectKeyId('q-063ad88d-1234-5678-9abc-def012345678')).toBe(
      true,
    )
    expect(isOpaqueObjectKeyId('30d9f2e126daeef4')).toBe(true)
  })

  it('rejects human names and short IDs', () => {
    // Short readable tokens and plain words must remain eligible as display names.
    expect(isOpaqueObjectKeyId('01jd8')).toBe(false)
    expect(isOpaqueObjectKeyId('01a')).toBe(false)
    expect(isOpaqueObjectKeyId('notebook-1')).toBe(false)
    expect(isOpaqueObjectKeyId('doc-099')).toBe(false)
    expect(isOpaqueObjectKeyId('visible-doc')).toBe(false)
    expect(isOpaqueObjectKeyId('internationalization')).toBe(false)
  })
})

describe('getObjectDisplayName', () => {
  it('names opaque-ID leaves from their nearest readable parent', () => {
    // Fall back to singularized parent names when the leaf segment is generated.
    expect(getObjectDisplayName(rehearsalQuestionKey)).toBe('Question')
    expect(getObjectDisplayName(rehearsalQuestionId)).toBe('Object')
    expect(
      getObjectDisplayName(
        'plugin-builds/063ad88d-1234-5678-9abc-def012345678',
      ),
    ).toBe('Plugin Build')
    expect(getObjectDisplayName(`trajectories/${rehearsalQuestionId}`)).toBe(
      'Trajectory',
    )
    expect(getObjectDisplayName(`batches/${rehearsalQuestionId}`)).toBe('Batch')
    expect(getObjectDisplayName(`status/${rehearsalQuestionId}`)).toBe('Status')
  })
})

describe('deriveObjectTabTitle', () => {
  it('prefers reported name over declared title, label provider, and body fields', () => {
    // Explicit viewer-reported names win over every lower-priority title source.
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionKey,
        typeId: 'glados/question',
        reportedName: '  Viewer   title \n second line ',
        declaredTitle: 'Declared title',
        labelProvider: () => 'Provider title',
        body: { title: 'Body title' },
      }),
    ).toBe('Viewer title')

    // Declared titles beat label providers and body fields.
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionKey,
        typeId: 'glados/question',
        declaredTitle: '  Declared   title \n second line ',
        labelProvider: () => 'Provider title',
        body: { prompt: 'Prompt title' },
      }),
    ).toBe('Declared title')

    // Label providers run before body fallbacks when no explicit or declared title exists.
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionKey,
        typeId: 'glados/question',
        labelProvider: () => '  Provider   title ',
        body: { prompt: 'Prompt title' },
      }),
    ).toBe('Provider title')
  })

  it('normalizes multiline question prompts and orders body fallback fields', () => {
    // Multiline prompts collapse to their first non-empty trimmed line.
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionKey,
        typeId: 'glados/question',
        body: {
          prompt: '\n   Should   we  ship?\nMore detail follows.',
        },
      }),
    ).toBe('Should we ship?')

    // Body fields follow title > displayName > summary > name > prompt precedence.
    expect(
      deriveObjectTabTitle({
        objectKey: 'notes/a',
        body: {
          title: 'Title Field',
          displayName: 'Display Field',
          summary: 'Summary Field',
          name: 'Name Field',
          prompt: 'Prompt Field',
        },
      }),
    ).toBe('Title Field')
    expect(
      deriveObjectTabTitle({
        objectKey: 'notes/a',
        body: {
          displayName: 'Display Field',
          summary: 'Summary Field',
          name: 'Name Field',
          prompt: 'Prompt Field',
        },
      }),
    ).toBe('Display Field')
    expect(
      deriveObjectTabTitle({
        objectKey: 'notes/a',
        body: {
          summary: 'Summary Field',
          name: 'Name Field',
          prompt: 'Prompt Field',
        },
      }),
    ).toBe('Summary Field')
    expect(
      deriveObjectTabTitle({
        objectKey: 'notes/a',
        body: {
          name: 'Name Field',
          prompt: 'Prompt Field',
        },
      }),
    ).toBe('Name Field')
    expect(
      deriveObjectTabTitle({
        objectKey: 'notes/a',
        body: { prompt: 'Prompt Field' },
      }),
    ).toBe('Prompt Field')
  })

  it('uses parent label while loading and type metadata for bare opaque IDs', () => {
    // Unloaded Question keys fall back to their readable parent or Object.
    expect(deriveObjectTabTitle({ objectKey: rehearsalQuestionKey })).toBe(
      'Question',
    )
    expect(deriveObjectTabTitle({ objectKey: rehearsalQuestionId })).toBe(
      'Object',
    )

    // Bare opaque keys upgrade to metadata displayName, humanized typeId, or viewerName.
    const metadataById = buildObjectTypeMetadataMap([
      {
        typeId: 'glados/question',
        registrationId: 1,
        metadata: { displayName: 'Question' },
      },
    ])
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionId,
        typeId: 'glados/question',
        metadataById,
      }),
    ).toBe('Question')
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionId,
        typeId: 'glados/question',
      }),
    ).toBe('Question')
    expect(
      deriveObjectTabTitle({
        objectKey: rehearsalQuestionId,
        viewerName: 'Question',
      }),
    ).toBe('Question')
  })

  it('keeps readable object keys ahead of generic type labels', () => {
    expect(
      deriveObjectTabTitle({
        objectKey: 'visible-doc',
        typeId: 'canvas',
      }),
    ).toBe('Visible Doc')
  })
})

describe('getObjectLabel', () => {
  it('prefers declared titles and falls back to type metadata for opaque Question IDs', () => {
    // Build type metadata for Question objects without declared titles.
    const metadataById = buildObjectTypeMetadataMap([
      {
        typeId: 'glados/question',
        registrationId: 1,
        metadata: { displayName: 'Question' },
      },
    ])

    // Use the normalized declaration title when available.
    expect(
      getObjectLabel(
        {
          objectKey: rehearsalQuestionId,
          typeId: 'glados/question',
          declaration: { title: 'Approve deployment?' },
        },
        metadataById,
      ),
    ).toBe('Approve deployment?')

    // Use the registered type display name when the opaque-ID object has no title.
    expect(
      getObjectLabel(
        {
          objectKey: rehearsalQuestionId,
          typeId: 'glados/question',
        },
        metadataById,
      ),
    ).toBe('Question')
  })
})
