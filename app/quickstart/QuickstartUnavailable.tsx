import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { Button } from '@s4wave/web/ui/button.js'

interface QuickstartUnavailableProps {
  quickstartId?: string
  // quickstartName and onEnableExperimental mark an experimental quickstart
  // that experimental features would show.
  quickstartName?: string
  homeHref?: string
  onBack?: () => void
  onEnableExperimental?: () => void
}

export function QuickstartUnavailable({
  quickstartId,
  quickstartName,
  homeHref = '/',
  onBack,
  onEnableExperimental,
}: QuickstartUnavailableProps) {
  const experimental = !!onEnableExperimental
  const title = experimental
    ? 'This quickstart is experimental'
    : 'Quickstart not available'
  const description = experimental
    ? `"${quickstartName ?? quickstartId}" is an experimental quickstart. Turn on experimental features in this browser to open it.`
    : quickstartId
      ? `The "${quickstartId}" quickstart is not part of the current public Spacewave catalog. Choose an available quickstart from the home page.`
      : 'This quickstart route is not part of the current public Spacewave catalog. Choose an available quickstart from the home page.'

  return (
    <div className="bg-background-landing flex min-h-screen w-full flex-1 items-center justify-center p-6">
      <div className="border-foreground/8 bg-background-get-started w-full max-w-md rounded-lg border p-6">
        <EmptyState title={title} description={description} variant="compact" />
        <div className="mt-6 flex justify-center gap-3">
          {onEnableExperimental && (
            <Button type="button" onClick={onEnableExperimental}>
              Turn on experimental features
            </Button>
          )}
          {onBack ? (
            <Button type="button" variant="outline" onClick={onBack}>
              Back to home
            </Button>
          ) : (
            <Button asChild variant="outline">
              <a href={homeHref}>Back to home</a>
            </Button>
          )}
        </div>
      </div>
    </div>
  )
}
