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
      // eslint-disable-next-line react-doctor/async-await-in-loop -- Seed writes are ordered within one mutable World transaction.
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
