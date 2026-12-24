import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { BlogReadingView } from './BlogReadingView.js'
import type { BlogPostData } from './types.js'

vi.mock('@s4wave/code/markdown.js', () => ({
  markdownCodeOptions: {},
}))

const published: BlogPostData = {
  name: 'published.md',
  title: 'Published Post',
  date: '2026-04-17',
  summary: '',
  tags: [],
  body: 'Published body',
}

const draft: BlogPostData = {
  name: 'untitled.md',
  title: 'untitled',
  date: '',
  summary: '',
  tags: [],
  body: 'Draft body',
}

describe('BlogReadingView', () => {
  afterEach(() => {
    cleanup()
  })

  it('does not render a selected non-published note as a reading post', () => {
    render(
      <BlogReadingView
        posts={[published, draft]}
        selectedPost={draft}
        onSelectPost={vi.fn()}
        authorRegistry={{}}
      />,
    )

    expect(screen.queryByText('untitled')).toBeNull()
    expect(screen.getByText('Published Post')).toBeDefined()
  })

  it('links an author profile only when its URL is safe', () => {
    const post = { ...published, author: 'ada' }
    const profileLink = (url: string) => {
      render(
        <BlogReadingView
          posts={[post]}
          selectedPost={post}
          onSelectPost={vi.fn()}
          authorRegistry={{ ada: { name: 'Ada', url } }}
        />,
      )
      const href = screen.getByText('Ada').closest('a')?.getAttribute('href')
      cleanup()
      return href
    }

    expect(profileLink('https://example.com/ada')).toBe(
      'https://example.com/ada',
    )
    expect(profileLink('file:///etc/passwd')).toBeUndefined()
  })

  it('drops unsafe URLs and raw HTML from a post body', () => {
    const renderBody = (body: string) => {
      const post = { ...published, body }
      const { container } = render(
        <BlogReadingView
          posts={[post]}
          selectedPost={post}
          onSelectPost={vi.fn()}
          authorRegistry={{}}
        />,
      )
      const prose = container.querySelector('.blog-prose')
      if (!prose) throw new Error('post body did not render')
      return prose
    }

    // A dropped URL leaves the link text or the image without its address.
    for (const url of [
      'javascript:alert(1)',
      'java\tscript:alert(1)',
      'data:image/svg+xml;base64,PHN2Zy8+',
      'file:///etc/passwd',
      'smb://host/share',
      '//evil.example/path',
    ]) {
      const prose = renderBody(
        `[inline](<${url}>) [reference][ref] ![image](<${url}>)\n\n[ref]: <${url}>`,
      )
      expect(prose.textContent).toContain('inline')
      expect(prose.querySelector('[href], [src]')).toBeNull()
      cleanup()
    }

    // Raw HTML shows as text and creates no element.
    const raw = renderBody(
      'before <b onclick="alert(1)">bold</b>\n\n<iframe srcdoc="hi"></iframe>\n\n<form action="/x"><input name="q"></form>',
    )
    expect(raw.querySelector('b, iframe, form, input')).toBeNull()
    expect(raw.textContent).toContain('<b onclick="alert(1)">')
    cleanup()

    // Ordinary Markdown links and images still work.
    const safe = renderBody(
      '[site](https://example.com/a) [post](./other) ![logo](./logo.png)',
    )
    expect(
      [...safe.querySelectorAll('a')].map((a) => a.getAttribute('href')),
    ).toEqual(['https://example.com/a', './other'])
    expect(safe.querySelector('img')?.getAttribute('src')).toBe('./logo.png')
  })
})
