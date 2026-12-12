import type { MySiteMapping, MySiteMappingOwnGroupOption } from '../types/mySites'

const nameKey = (name: string) => name.trim().toLowerCase()
export const spaceLabel = (name: string, always = false) => {
  const leading = name.length - name.trimStart().length
  const trailing = name.length - name.trimEnd().length
  return leading || trailing || always ? `首部空格 ${leading}，尾部空格 ${trailing}` : ''
}

// Only stored names count as configurations. The read API also appends temporary
// sources from connections, which may belong to the same group as a stored item.
export const partitionGroupMappings = (
  ownGroups: MySiteMappingOwnGroupOption[], mappings: MySiteMapping[], storedNames?: string[],
) => {
  const groups = [...new Map(ownGroups.map(group => [group.id, group])).values()]
  const currentNames = groups.map(group => group.groupName)
  const current = new Set(currentNames)
  const names = storedNames ?? mappings.map(m => m.ownGroup)
  const counts = (values: string[]) => {
    const result = new Map<string, number>()
    for (const value of values) result.set(value, (result.get(value) ?? 0) + 1)
    return result
  }
  const currentCounts = counts(currentNames)
  const storedCounts = counts(names)
  const conflicts = new Set<string>()
  for (const values of [currentNames, names]) {
    for (const [key, count] of counts(values.map(nameKey))) {
      if (count > 1) conflicts.add(key)
    }
  }
  const currentKeys = new Set(currentNames.map(nameKey))
  for (const name of names) {
    if (!current.has(name) && currentKeys.has(nameKey(name))) conflicts.add(nameKey(name))
  }
  const conflict = (name: string) => conflicts.has(nameKey(name))
  const byName = new Map(mappings.map(mapping => [mapping.ownGroup, mapping]))
  const stored = new Map<string, MySiteMapping[]>()
  for (const mapping of mappings) {
    const entries = stored.get(mapping.ownGroup) ?? []
    entries.push(mapping)
    stored.set(mapping.ownGroup, entries)
  }
  const history = names.flatMap((name, index) => {
    if (current.has(name) && !conflict(name)) return []
    const mapping = stored.get(name)?.shift()
    if (!mapping) return []
    const unique = storedCounts.get(name) === 1
    const remaining = names.filter(other => other !== name && nameKey(other) === nameKey(name))
    const restores = remaining.length === 1 && byName.get(remaining[0]!)?.enableAutoPricing === true
    return [{ index, mapping, removable: !!storedNames && !current.has(name) && unique, restores }]
  })
  return { groups, currentCounts, byName, conflict, history }
}
