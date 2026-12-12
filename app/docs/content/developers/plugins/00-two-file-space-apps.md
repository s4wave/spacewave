---
title: Write a Two-File Space App
section: plugins
order: 0
summary: Build and install a live shared Space app from two TypeScript files (app.ts and view.tsx) with no project file or build config.
---

For the Color votes app below, put two TypeScript files in the same folder
in your Space.

- `app.ts` declares the app's identity, stored collections, named mutations, named live queries, and initial creation seed.
- `view.tsx` draws the user interface in React using the kit components from `@s4wave/ui` and live hooks from `spacewave/view`.

In Space settings, select the folder, press **Build** and install the
result. Everyone in the Space can then create and use the app together. You
don't need `bldr.yaml`, `bldr.star`, `package.json` or `vite.config.ts` for
this example.

## Complete example: Color votes

### `app.ts`

```ts
import { defineApp, z } from 'spacewave/app'

const starters = [
  ['blue', 'Ocean blue', '#247ac5'],
  ['green', 'Sea glass', '#439477'],
  ['coral', 'Coral', '#d36b5e'],
] as const

export default defineApp({
  id: 'colors/votes',
  version: 1,
  title: 'Color votes',
  description: 'Choose a color and vote together.',
  icon: 'palette',
  collections: {
    colors: z.object({
      name: z.string().min(1),
      hex: z.string().regex(/^#[0-9a-fA-F]{6}$/),
      likes: z.number().int().nonnegative(),
    }),
  },
})
  .mutation('seed', async ({ colors }) => {
    for (const [id, name, hex] of starters)
      await colors.putIfAbsent(id, { name, hex, likes: 0 })
  })
  .mutation(
    'like',
    z.object({ id: z.string().min(1) }),
    async ({ colors }, { id }) => {
      const color = await colors.update(id, (c) => ({
        ...c,
        likes: c.likes + 1,
      }))
      return color.likes
    },
  )
  .query(
    'ranked',
    z.object({ search: z.string() }),
    async ({ colors }, { search }) => {
      const rows = await colors.all()
      return rows
        .filter(({ value }) =>
          value.name.toLowerCase().includes(search.toLowerCase()),
        )
        .toSorted(
          (a, b) => b.value.likes - a.value.likes || a.key.localeCompare(b.key),
        )
    },
  )
  .create('colors', 'seed')
```

### `view.tsx`

```tsx
import { useState } from 'react'
import { defineView, useMutation, useQuery } from 'spacewave/view'
import { Button, EmptyState, Page, SearchBox } from '@s4wave/ui'
import app from './app'

const Dot = ({ hex }: { hex: string }) => (
  <svg className="size-5" viewBox="0 0 20 20" aria-hidden="true">
    <circle cx="10" cy="10" r="10" fill={hex} />
  </svg>
)

export default defineView(app, function Colors() {
  const [search, setSearch] = useState('')
  const [picked, setPicked] = useState<string>()
  const colors = useQuery(app, 'ranked', { search })
  const like = useMutation(app, 'like')
  const seed = useMutation(app, 'seed')
  const current = colors.find((row) => row.key === picked)

  return (
    <Page
      title="Color votes"
      lead="Pick a color. Every vote is shared with this Space."
    >
      <SearchBox label="Find a color" value={search} onChange={setSearch} />
      {colors.map(({ key, value }) => (
        <Button
          key={key}
          pressed={key === picked}
          onClick={() => setPicked(key)}
        >
          <Dot hex={value.hex} /> {value.name} · {value.likes}
        </Button>
      ))}
      {colors.length === 0 && (
        <EmptyState
          title={
            search ? 'No matching colors.' : 'Add the starter colors to begin.'
          }
          action={
            !search && (
              <Button disabled={seed.pending} onClick={() => seed()}>
                Add starter colors
              </Button>
            )
          }
        />
      )}
      <Button
        disabled={!current || like.pending}
        onClick={() => current && like({ id: current.key })}
      >
        {current ? `Vote for ${current.value.name}` : 'Select a color to vote'}
      </Button>
    </Page>
  )
})
```

## Carried imports (no `package.json` required)

You can import from these five modules without adding any files to the app
folder.

- `spacewave/app` — `defineApp`, `z`, `fail(message)`. Never import React in `app.ts`.
- `spacewave/view` — `defineView`, `useQuery`, `useRows`, `useMutation`, `useRefreshing`, and types `RowOf`, `Mutate`.
- `@s4wave/ui` — Spacewave's UI kit components.
- `react` — standard React hooks (`useState`, `useMemo`, etc.).
- `zod` — the same Zod v4 instance re-exported as `z` from `spacewave/app`.

To use any additional npm package, add both `package.json` and `bun.lock` pinning that package. Unpinned bare imports are refused without making any network request.

## Data API (`spacewave/app`)

`defineApp({ id, version, title, description?, icon?, collections })` starts a chained declaration:

- `.mutation(name, run)` or `.mutation(name, inputSchema, run)` declares a replayable write. Each collection on `db` has:
  - `get(key)` — returns the validated value or `undefined`.
  - `all(prefix?)` — returns `{ key: string, value: T }[]`.
  - `put(key, value)` — inserts or replaces a record.
  - `delete(key)` — deletes a record.
  - `update(key, fn)` — reads the record, applies `fn`, writes the result, and returns it; throws `VALIDATION` if missing.
  - `putIfAbsent(key, value)` — writes only when absent and returns `boolean`.
  - Call `fail('Readable message')` to reject a mutation with a message shown to the user.
- `.query(name, run)` or `.query(name, inputSchema, run)` declares a live read. Each collection on `db` has `get(key)` and `all(prefix?)`.
- `.create(objectKey, seedMutationName?)` registers the Quickstart object key and optional initial seed mutation.

## View API (`spacewave/view`) and what the frame owns

`defineView(app, Component)` wraps your component in Spacewave's app frame. Do **not** write attachment, loading, error boundary, or retry branches in `view.tsx`:

- **Attachment & loading:** The frame attaches to the live Space object and displays Spacewave's loading placeholder until the first query rows arrive.
- **Live reads:** `useQuery(app, name, args)` (or `useQuery(app, name)` for zero-arg queries) returns the rows directly with no loading flag. `useRows(app, collectionName, prefix?)` reads a collection directly without declaring a query. Multiple hooks asking the same question share one live stream.
- **Catching up:** When query arguments change (such as typing in `SearchBox`), `useQuery` keeps returning the previous rows while the new rows load, the frame shows a quiet **Catching up…** mark, and `useRefreshing()` is `true`.
- **Refused mutations:** `const act = useMutation(app, 'name')` returns a callable function with `act.pending`, `act.error`, and `act.retry()`. When a mutation fails, the frame shows a notice with the handler's message, **Try again** (reusing the same request ID), and **Dismiss**. Pass `{ notice: false }` to suppress the frame notice and render `act.error` yourself.
- **Lost connection & build mismatch:** A lost connection replaces the view with **Could not load** and a **Retry** button. Objects newer than the installed build or with a missing build each show their own message.

## UI kit (`@s4wave/ui`) and styling

Prefer kit components before writing CSS classes:

- Layout & typography: `Page` (`title`, `lead?`, `children`), `Stack` (`direction`, `gap`, `align`, `justify`, `wrap`), `Card` (`CardHeader`, `CardTitle`, `CardDescription`, `CardContent`, `CardFooter`), `Label`, `Badge`.
- Controls: `Button` (`disabled`, `pressed`, `variant`, `size`, `onClick`), `Input`, `SearchBox` (`label`, `value`, `onChange`), `SegmentedControl`, `Tabs` (`TabsList`, `TabsTrigger`, `TabsContent`), `Icon` (typed host icon names such as `palette`, `check`, `plus`, `trash`, `search`, `list`, `alert`, `star`).
- Data & overlays: `List` (with `useListState`), `Table`, `Dialog`, `Popover`, `Tooltip`.
- States: `EmptyState` (`title`, `description?`, `action?`), `ErrorState`, `LoadingCard`, `LoadingInline`, `Spinner`.

For custom spacing or layout, use Tailwind v4 utilities in `view.tsx` or the
local files it imports. Spacewave automatically compiles the classes against
its theme and limits them to your app's pane. When someone switches themes,
the app updates without a rebuild.
