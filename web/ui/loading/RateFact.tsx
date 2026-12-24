// RateFact is one transfer rate: a muted 12px label over its value, set in
// tabular numerals so the rate does not jitter as it updates.
export function RateFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <dt className="text-foreground-alt text-xs">{label}</dt>
      <dd className="text-foreground truncate text-xs font-medium tabular-nums">
        {value}
      </dd>
    </div>
  )
}
