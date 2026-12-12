import { createElement, type ReactElement } from 'react'

import {
  readAppDeclaration,
  type AppDeclarationData,
} from '../../sdk/app/index.js'
import { publicError } from '../../sdk/sync/errors.js'
import {
  FrameErrorPanel,
  FrameStyleWrapper,
  SpaceAppFrame,
  type SpaceAppViewProps,
  type ViewStyleConfig,
} from './frame.js'

/**
 * defineView wraps a view component with SpaceAppFrame so attachment, loading,
 * error recovery, live query sharing, and mutation notices belong to the frame.
 */
export function defineView(
  app: { readonly id: string },
  render: () => ReactElement,
  viewStyle?: ViewStyleConfig,
): (props: SpaceAppViewProps) => ReactElement {
  return function SpaceAppView(props: SpaceAppViewProps): ReactElement {
    let declaration: AppDeclarationData
    try {
      declaration = readAppDeclaration(app)
    } catch (error) {
      return createElement(
        'div',
        { 'data-slot': 'space-app-frame' },
        createElement(FrameErrorPanel, {
          error: publicError(error),
          onRetry: () => {},
        }),
      )
    }
    return createElement(SpaceAppFrame, {
      ...props,
      declaration,
      render,
      viewStyle,
    })
  }
}

/**
 * withViewStyle wraps a defineView component in a build-chosen PluginStyleScope
 * so compiled Tailwind utility classes apply only inside the app's pane.
 */
export function withViewStyle(
  View: (props: SpaceAppViewProps) => ReactElement,
  viewStyle: ViewStyleConfig,
): (props: SpaceAppViewProps) => ReactElement {
  return function StyledSpaceAppView(props: SpaceAppViewProps): ReactElement {
    return createElement(
      FrameStyleWrapper,
      { viewStyle },
      createElement(View, props),
    )
  }
}
