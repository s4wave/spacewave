/** PluginChoice is a World object a plugin picker offers. */
export interface PluginChoice {
  /** World object key the picker reports when picked. */
  key: string
  /** Human-readable name, the key itself when the object has none. */
  label: string
}

/** filterPluginChoices narrows choices by case-insensitive match on label or key, capped at limit. */
export function filterPluginChoices<T extends PluginChoice>(
  choices: readonly T[],
  query: string,
  limit: number,
): { items: T[]; hiddenCount: number } {
  const needle = query.trim().toLowerCase()
  const matched = choices.filter(
    (choice) =>
      choice.label.toLowerCase().includes(needle) ||
      choice.key.toLowerCase().includes(needle),
  )
  return {
    items: matched.slice(0, limit),
    hiddenCount: Math.max(0, matched.length - limit),
  }
}
