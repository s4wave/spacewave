import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { CredentialSetup } from './CredentialSetup.js'
import { maskKey, placeKey, type CredentialField } from './credential-setup.js'

// fields are a client ID and a secret that each have a shape of their own.
const fields: CredentialField[] = [
  { key: 'id', label: 'Client ID', shape: (v) => v.startsWith('cid_') },
  { key: 'secret', label: 'Client secret', shape: (v) => v.startsWith('sk_') },
]

// ignore stands in for a handler the markup never calls.
const ignore = () => {}

describe('placeKey', () => {
  it('moves a key to the field whose shape it has', () => {
    // A secret pasted into the ID field lands in the secret field.
    expect(placeKey(fields, { id: '' }, 'id', '  sk_live_1 ')).toEqual({
      values: { id: '', secret: 'sk_live_1' },
      moved: 'secret',
    })
  })

  it('keeps a key in the field that received it otherwise', () => {
    // A value with no other field's shape stays where it was pasted.
    expect(placeKey(fields, {}, 'id', 'cid_2')).toEqual({
      values: { id: 'cid_2' },
      moved: undefined,
    })
  })
})

describe('CredentialSetup', () => {
  it('says the refusal beside the field it names', () => {
    // The refusal marks its field and no other.
    const markup = renderToStaticMarkup(
      <CredentialSetup
        title="Connect Stripe"
        connectedTitle="Stripe connected"
        fields={fields}
        values={{ id: 'cid_1', secret: 'sk_1' }}
        phase="editing"
        refusal={{ field: 'secret', text: 'Stripe refused the secret.' }}
        onChange={ignore}
        onConnect={ignore}
      />,
    )
    expect(markup).toContain('Stripe refused the secret.')
    expect(markup.match(/aria-invalid="true"/g)).toHaveLength(1)
    expect(markup).not.toContain('<form')
  })

  it('folds the form away to the masked keys once connected', () => {
    // Connected shows the last four characters and offers Replace keys.
    const markup = renderToStaticMarkup(
      <CredentialSetup
        title="Connect Stripe"
        connectedTitle="Stripe connected"
        fields={fields}
        values={{ id: 'cid_123456', secret: 'sk_abcdef' }}
        phase="connected"
        onChange={ignore}
        onConnect={ignore}
        onReplace={ignore}
      />,
    )
    expect(markup).toContain('Stripe connected')
    expect(markup).toContain(maskKey('sk_abcdef'))
    expect(markup).not.toContain('sk_abcdef<')
    expect(markup).toContain('Replace keys')
  })
})
