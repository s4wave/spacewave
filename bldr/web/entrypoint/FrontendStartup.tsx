import { Suspense, useMemo, type ComponentType, type ReactNode } from 'react'
import type { WebDocument } from '@aptre/bldr'
import {
  resolveViewModule,
  useBldrContext,
  ViewModuleMount,
  type ResolvedViewModule,
} from '@aptre/bldr-react'

/** FrontendStartup loads editable startup UI after the document connects. */
export function FrontendStartup({ fallback }: { fallback?: ReactNode }) {
  const webDocument = useBldrContext()?.webDocument
  const startup = useMemo(() => loadStartup(webDocument), [webDocument])
  return (
    <Suspense fallback={fallback}>
      <ViewModuleMount promise={startup} componentProps={{}} />
    </Suspense>
  )
}

/** loadStartup imports the startup view wrapper once the document serves it. */
async function loadStartup(
  webDocument: WebDocument | undefined,
): Promise<ResolvedViewModule<{ default: ComponentType }>> {
  if (!webDocument) {
    throw new Error('A live startup view requires a Bldr document')
  }
  const path = await webDocument.resolveFrontend(
    globalThis.__bldrFrontendStartup!,
  )
  const mod = await import(/* @vite-ignore */ path)
  return resolveViewModule<{ default: ComponentType }>(mod)
}
