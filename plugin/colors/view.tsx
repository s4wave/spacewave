import { useState } from 'react'
import { defineView, useMutation, useQuery } from 'spacewave/view'
import { Button, EmptyState, Page, SearchBox } from '@s4wave/ui'
import app from './app.js'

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
