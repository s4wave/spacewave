import { useState } from 'react'

import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
  EmptyState,
  ErrorState,
  ICON_NAMES,
  Icon,
  Input,
  Label,
  List,
  LoadingCard,
  Page,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SearchBox,
  SegmentedControl,
  Stack,
  Table,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
  useListState,
  type ListItem,
  type TableColumn,
} from '@s4wave/ui'

// SampleListRow renders one sample color row inside List.
function SampleListRow({ item }: { item: ListItem<{ name: string }> }) {
  return <div className="px-2 py-1 text-sm">{item.data?.name ?? ''}</div>
}

interface SampleRow {
  readonly id: string
  readonly name: string
  readonly votes: number
}

const sampleRows: SampleRow[] = [
  { id: 'blue', name: 'Ocean blue', votes: 4 },
  { id: 'green', name: 'Sea glass', votes: 2 },
  { id: 'coral', name: 'Coral', votes: 1 },
]

const sampleColumns: TableColumn<SampleRow>[] = [
  {
    key: 'name',
    label: 'Color',
    text: (row) => row.name,
  },
  {
    key: 'votes',
    label: 'Votes',
    text: (row) => String(row.votes),
    end: true,
  },
]

// KitOverlayControls showcases Dialog, Popover, and Tooltip inside the pane.
function KitOverlayControls() {
  return (
    <TooltipProvider>
      <Stack direction="horizontal" gap="sm" wrap>
        <Dialog>
          <DialogTrigger asChild>
            <Button variant="outline" size="sm">
              Open dialog
            </Button>
          </DialogTrigger>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Kit dialog</DialogTitle>
              <DialogDescription>
                Dialog content styled with Spacewave tokens.
              </DialogDescription>
            </DialogHeader>
          </DialogContent>
        </Dialog>

        <Popover>
          <PopoverTrigger asChild>
            <Button variant="outline" size="sm">
              Open popover
            </Button>
          </PopoverTrigger>
          <PopoverContent>Popover content</PopoverContent>
        </Popover>

        <Tooltip>
          <TooltipTrigger asChild>
            <Button variant="outline" size="sm">
              Hover tooltip
            </Button>
          </TooltipTrigger>
          <TooltipContent>Tooltip text</TooltipContent>
        </Tooltip>
      </Stack>
    </TooltipProvider>
  )
}

/** KitDebug renders every @s4wave/ui kit component in its interactive states at narrow and full widths. */
export function KitDebug() {
  // Maintain interactive demo state for controls, tabs, and viewport width preview.
  const [search, setSearch] = useState('')
  const [segment, setSegment] = useState<'all' | 'active'>('all')
  const [pressed, setPressed] = useState(true)
  const [narrow, setNarrow] = useState(false)
  const listState = useListState(null, 'kitListDebug')
  const tableState = useListState(null, 'kitTableDebug')

  const filtered = sampleRows.filter((row) =>
    row.name.toLowerCase().includes(search.toLowerCase()),
  )

  return (
    <div data-testid="kit-debug" className={narrow ? 'mx-auto w-80' : 'w-full'}>
      <Page
        title="@s4wave/ui kit"
        lead="Every primitive exported for two-file Space apps."
      >
        <Stack direction="horizontal" gap="sm" align="center" wrap>
          <Button
            size="sm"
            variant="outline"
            pressed={narrow}
            onClick={() => setNarrow((v) => !v)}
          >
            {narrow ? 'Narrow 320 px' : 'Full width'}
          </Button>
          <Button
            size="sm"
            pressed={pressed}
            onClick={() => setPressed((v) => !v)}
          >
            <Icon name="palette" />
            Pressed state
          </Button>
          <Badge>Ready</Badge>
        </Stack>

        <SearchBox label="Filter colors" value={search} onChange={setSearch} />

        <Stack gap="xs">
          <Label htmlFor="kit-debug-input">Item label</Label>
          <Input id="kit-debug-input" placeholder="Type a value" />
        </Stack>

        <SegmentedControl
          label="Filter mode"
          value={segment}
          onChange={setSegment}
          options={[
            { value: 'all', label: 'All' },
            { value: 'active', label: 'Active' },
          ]}
        />

        <Tabs defaultValue="list">
          <TabsList>
            <TabsTrigger value="list">List</TabsTrigger>
            <TabsTrigger value="table">Table</TabsTrigger>
            <TabsTrigger value="icons">Icons</TabsTrigger>
          </TabsList>
          <TabsContent value="list">
            <Card>
              <CardHeader>
                <CardTitle>Colors list</CardTitle>
                <CardDescription>Shared Space rows</CardDescription>
              </CardHeader>
              <CardContent>
                <List
                  items={filtered.map((row) => ({
                    id: row.id,
                    data: { name: row.name },
                  }))}
                  state={listState}
                  label="Sample colors"
                  rowComponent={SampleListRow}
                />
              </CardContent>
            </Card>
          </TabsContent>
          <TabsContent value="table">
            <Table
              rows={filtered.map((row) => ({ id: row.id, data: row }))}
              columns={sampleColumns}
              state={tableState}
              label="Sample color table"
            />
          </TabsContent>
          <TabsContent value="icons">
            <Stack direction="horizontal" gap="sm" wrap>
              {ICON_NAMES.slice(0, 12).map((name) => (
                <Icon key={name} name={name} label={name} />
              ))}
            </Stack>
          </TabsContent>
        </Tabs>

        <KitOverlayControls />

        <EmptyState
          variant="compact"
          title="No items yet"
          action={<Button size="sm">Add item</Button>}
        />
        <ErrorState
          variant="inline"
          message="Could not sync changes"
          onRetry={() => {}}
        />
        <LoadingCard view={{ state: 'loading', title: 'Loading' }} />
      </Page>
    </div>
  )
}
