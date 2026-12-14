import { LuChevronDown, LuGitBranch, LuTag } from 'react-icons/lu'

import type { ListRefsResponse } from '@s4wave/sdk/git/repo.pb.js'

import { cn } from '@s4wave/web/style/utils.js'
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
} from '@s4wave/web/ui/DropdownMenu.js'

// RefSelectorProps are props for the RefSelector component.
export interface RefSelectorProps {
  effectiveRef: string | null
  refsResponse: ListRefsResponse | null
  loading: boolean
  onRefSelect: (refName: string) => void
}

// RefSelector renders a dropdown menu for selecting branches and tags. The
// branch the repository opens on is marked Default.
export function RefSelector({
  effectiveRef,
  refsResponse,
  loading,
  onRefSelect,
}: RefSelectorProps) {
  const branches = refsResponse?.branches ?? []
  const tags = refsResponse?.tags ?? []
  const displayName = effectiveRef ?? (loading ? 'Loading…' : 'No branch')

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label={`Branch or tag: ${displayName}`}
          title={effectiveRef ?? undefined}
          className={cn(
            'text-topbar-menu text-topbar-button-text hover:text-topbar-button-text-hi hover:bg-pulldown-hover flex h-6 min-w-0 shrink items-center gap-1 rounded px-1 select-none pointer-coarse:h-11',
            loading && 'opacity-60',
          )}
          disabled={loading}
        >
          <LuGitBranch
            aria-hidden
            className="text-foreground-alt size-3.5 shrink-0"
          />
          <span className="max-w-30 truncate">{displayName}</span>
          <LuChevronDown
            aria-hidden
            className="text-foreground-alt size-3 shrink-0"
          />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="start"
        variant="compact"
        className="max-h-75 min-w-45 overflow-y-auto"
      >
        {branches.length > 0 && (
          <DropdownMenuGroup>
            <DropdownMenuLabel>
              <div className="flex items-center gap-1">
                <LuGitBranch className="size-3" />
                <span>Branches</span>
              </div>
            </DropdownMenuLabel>
            {branches.map((branch) => (
              <DropdownMenuItem
                key={branch.name}
                onClick={() => onRefSelect(branch.name ?? '')}
                variant={effectiveRef === branch.name ? 'selected' : 'default'}
              >
                <span className="truncate">{branch.name}</span>
                {branch.isHead && (
                  <span className="text-foreground-alt/70 ml-auto shrink-0 text-xs">
                    Default
                  </span>
                )}
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        )}
        {branches.length > 0 && tags.length > 0 && <DropdownMenuSeparator />}
        {tags.length > 0 && (
          <DropdownMenuGroup>
            <DropdownMenuLabel>
              <div className="flex items-center gap-1">
                <LuTag className="size-3" />
                <span>Tags</span>
              </div>
            </DropdownMenuLabel>
            {tags.map((tag) => (
              <DropdownMenuItem
                key={tag.name}
                onClick={() => onRefSelect(tag.name ?? '')}
                variant={effectiveRef === tag.name ? 'selected' : 'default'}
              >
                <span className="truncate">{tag.name}</span>
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        )}
        {branches.length === 0 && tags.length === 0 && !loading && (
          <div className="text-foreground-alt px-2 py-1.5 text-xs">
            No branches or tags yet
          </div>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
