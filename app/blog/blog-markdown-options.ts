import { MarkdownLink } from '@s4wave/app/docs/MarkdownLink.js'

import { YouTubeEmbed } from './BlogMarkdown.js'

export const blogMarkdownOptions = {
  overrides: {
    a: { component: MarkdownLink },
    'yt-embed': {
      component: YouTubeEmbed,
    },
  },
} as const
