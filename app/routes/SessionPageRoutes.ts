import {
  createElement,
  Suspense,
  type ComponentProps,
  type FC,
  type ReactElement,
  type ReactNode,
} from 'react'

import { SessionFrame } from '@s4wave/app/session/SessionFrame.js'
import { Route } from '@s4wave/web/router/router.js'

import { LazySessionPages } from './LazySessionPages.js'
import { SESSION_PAGE_PREFIXES } from './session-page-path.js'

const SessionRoute = Route as FC<
  Omit<ComponentProps<typeof Route>, 'children'> & { children?: ReactNode }
>

// SessionPageRoutes keeps informational pages and their loading state in the
// session frame.
export const SessionPageRoutes: ReactElement[] = SESSION_PAGE_PREFIXES.map(
  (prefix) =>
    createElement(
      SessionRoute,
      { key: prefix, path: `/${prefix}/*` },
      createElement(
        SessionFrame,
        null,
        createElement(
          Suspense,
          { fallback: null },
          createElement(LazySessionPages),
        ),
      ),
    ),
)
