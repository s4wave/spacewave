import React, { Suspense, useMemo, useState } from 'react'
import { WebViewErrorBoundary } from './web-view-error-boundary.js'
import type { LoadedProtoComponent } from './react-component.js'
import { useMemoUint8Array } from './hooks.js'
import { resolveViewModule, ViewModuleMount } from './view-loader.js'
import { loadWebViewScriptModule } from './web-view-module-loader.js'

// IReactComponentContainerProps are props for ReactComponentContainer.
export interface IReactComponentContainerProps {
  // scriptPath is the function component script path to render.
  scriptPath: string
  // componentProps is an optional props message to the component.
  componentProps?: Uint8Array
  // onReady is called when the component is ready.
  onReady?: () => void
}

// ReactComponentContainer imports and initializes a ReactComponent script.
export function ReactComponentContainer(props: IReactComponentContainerProps) {
  const componentProps = useMemoUint8Array(props.componentProps ?? null)
  const [retryAttempt, setRetryAttempt] = useState(0)

  // Reallocate the module promise on retry so recoverable load failures retry cleanly.
  const modulePromise = useMemo(() => {
    void retryAttempt
    return loadWebViewScriptModule(props.scriptPath).then((mod) =>
      resolveViewModule<{ default: LoadedProtoComponent }>(mod),
    )
  }, [props.scriptPath, retryAttempt])

  // Render through the unified view loader so F2 updates remount only this view.
  return (
    <WebViewErrorBoundary
      onRecoverableRetry={() => setRetryAttempt((attempt) => attempt + 1)}
    >
      <Suspense fallback={null}>
        <ViewModuleMount
          promise={modulePromise}
          componentProps={{ componentProps: componentProps ?? undefined }}
          onReady={props.onReady}
        />
      </Suspense>
    </WebViewErrorBoundary>
  )
}
