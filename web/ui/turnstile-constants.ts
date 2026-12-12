// TURNSTILE_PROD_SITE_KEY is the Cloudflare Turnstile public site key.
export const TURNSTILE_PROD_SITE_KEY = '0x4AAAAAACr84TeZC0nMMY9O'
export const TURNSTILE_TEST_SITE_KEY = '1x00000000000000000000AA'
export const TURNSTILE_TEST_TOKEN = 'XXXX.DUMMY.TOKEN.XXXX'

export function isTurnstileBypassed(siteKey: string): boolean {
  return siteKey === TURNSTILE_TEST_SITE_KEY
}
