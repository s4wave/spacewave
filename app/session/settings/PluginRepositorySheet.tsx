import { JsModuleKind } from '@go/github.com/s4wave/spacewave/bldr/plugin/modulekind/modulekind.pb.js'
import type {
  Dependency,
  Plugin,
} from '@go/github.com/s4wave/spacewave/bldr/project/validate/validate.pb.js'
import type { ValidatePluginRepositoryResponse } from '@s4wave/sdk/space/space.pb.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@s4wave/web/ui/sheet.js'

// moduleKinds labels the kinds of a plugin's JavaScript modules.
const moduleKinds: Record<number, string> = {
  [JsModuleKind.BACKEND]: 'Backend',
  [JsModuleKind.FRONTEND]: 'Frontend',
}

/**
 * PluginRepositorySheet shows what a fetched repository's checked-out commit
 * declares before anything in it runs. It renders the validation the Space
 * returned and decides nothing itself: a refused repository offers no build,
 * and a review of a commit the repository has since left must be repeated.
 */
export function PluginRepositorySheet({
  repository,
  review,
  device,
  stale,
  busy,
  onConfirm,
  onClose,
}: {
  repository: string
  review: ValidatePluginRepositoryResponse
  device: string
  stale: boolean
  busy: boolean
  onConfirm: () => void
  onClose: () => void
}) {
  // Split the validation into what the sheet lists.
  const commit = review.commit ?? ''
  const refusals = review.validation?.refusals ?? []
  const plugins = review.validation?.plugins ?? []
  const dependencies = review.validation?.dependencies ?? []
  const direct = dependencies.filter((dependency) => dependency.direct)
  const canBuild =
    refusals.length === 0 && plugins.length > 0 && !stale && !busy

  return (
    <Sheet open onOpenChange={(open) => !open && onClose()}>
      <SheetContent className="overflow-y-auto">
        <SheetHeader>
          <SheetTitle>Review {repository}</SheetTitle>
          <SheetDescription>
            Commit {commit.slice(0, 7)}. Nothing from this repository has run.
          </SheetDescription>
        </SheetHeader>
        <div className="space-y-5 px-4 text-xs">
          {stale && (
            <p role="alert" className="text-destructive text-xs">
              The repository has moved to another commit. Review it again.
            </p>
          )}
          {refusals.length > 0 ? (
            <section role="alert" aria-label="Refused">
              <h3 className="text-destructive text-xs font-medium">
                Spacewave will not build this repository
              </h3>
              <ul className="text-foreground-alt mt-1 list-disc space-y-1 pl-4 text-xs">
                {refusals.map((refusal) => (
                  <li key={refusal.reason}>{refusal.reason}</li>
                ))}
              </ul>
            </section>
          ) : (
            <>
              <section aria-label="Plugins">
                <h3 className="text-foreground text-xs font-medium">Plugins</h3>
                <ul className="border-foreground/6 bg-background-card/30 divide-foreground/6 mt-2 divide-y rounded-lg border">
                  {plugins.map((plugin) => (
                    <PluginItem key={plugin.manifestId} plugin={plugin} />
                  ))}
                </ul>
              </section>
              <section aria-label="Dependencies">
                <h3 className="text-foreground text-xs font-medium">
                  Dependencies
                </h3>
                <p className="text-foreground-alt mt-1 text-xs">
                  {dependencySummary(direct, dependencies.length)}
                </p>
              </section>
              <section aria-label="Target">
                <h3 className="text-foreground text-xs font-medium">Target</h3>
                <p className="text-foreground-alt mt-1 text-xs">
                  Builds on {device} into your Developer Space, at this commit
                  only.
                </p>
              </section>
            </>
          )}
        </div>
        <SheetFooter className="flex-row justify-end">
          <DashboardButton icon={null} onClick={onClose}>
            Cancel
          </DashboardButton>
          {refusals.length === 0 && (
            <DashboardButton
              variant="primary"
              icon={null}
              disabled={!canBuild}
              onClick={onConfirm}
            >
              Build
            </DashboardButton>
          )}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}

/** PluginItem lists one declared plugin and its modules. */
function PluginItem({ plugin }: { plugin: Plugin }) {
  return (
    <li className="px-3.5 py-3">
      <p className="text-foreground font-mono text-xs">{plugin.manifestId}</p>
      {plugin.description && (
        <p className="text-foreground-alt mt-0.5 text-xs">
          {plugin.description}
        </p>
      )}
      <ul className="text-foreground-alt/70 mt-1 font-mono text-xs">
        {(plugin.modules ?? []).map((module) => (
          <li key={module.path}>
            {moduleKinds[module.kind ?? 0] ?? 'Module'}: {module.path}
          </li>
        ))}
      </ul>
    </li>
  )
}

/** dependencySummary lists the direct dependencies and counts the rest. */
function dependencySummary(direct: Dependency[], total: number): string {
  // A repository without packages installs nothing.
  if (total === 0) return 'None.'

  // List the direct dependencies, then count the packages they pull in.
  const names = direct.map(({ name, version }) => `${name}@${version}`)
  const indirect = total - direct.length
  const pinned = `each pinned by its content hash`
  if (indirect === 0) return `${names.join(', ')}, ${pinned}.`
  const more = `${indirect} more package${indirect === 1 ? '' : 's'}`
  if (names.length === 0) return `${more}, ${pinned}.`
  return `${names.join(', ')} and ${more}, ${pinned}.`
}
