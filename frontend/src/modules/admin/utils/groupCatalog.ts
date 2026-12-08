import { t, te } from '@/locales'

export interface GroupCatalogFields {
  detectedPlatforms?: string[]
  modelAvailability?: 'available' | 'unavailable'
}

export const readGroupCatalogMetadata = (source: {
  detectedPlatforms?: unknown
  modelAvailability?: unknown
} | null | undefined) => {
  const rawCategories = source?.detectedPlatforms
  const categories = new Set<string>()
  if (Array.isArray(rawCategories)) {
    for (const name of rawCategories) {
      if (typeof name !== 'string' || !name || /^\p{White_Space}|\p{White_Space}$/u.test(name) || /[\p{Cc},]/u.test(name)) {
        categories.clear()
        break
      }
      categories.add(name)
    }
  }
  const availability = source?.modelAvailability
  return {
    detectedPlatforms: [...categories].sort(),
    modelAvailability: availability === 'available' || availability === 'unavailable' ? availability : undefined,
    categoryConfirmed: categories.size > 0 && !categories.has('unknown'),
  }
}

export const groupCatalogCategoryLabel = (category: string): string => {
  const key = `admin.groupCatalog.categories.${category}`
  return te(key) ? t(key) : category
}

export const groupCatalogCategorySummary = (catalog: ReturnType<typeof readGroupCatalogMetadata>): string => {
  if (!catalog.detectedPlatforms.length) return t('admin.groupCatalog.unconfirmed')
  return catalog.detectedPlatforms.map(groupCatalogCategoryLabel).join('、')
}

export const groupCatalogNoticeKeys = (catalog: ReturnType<typeof readGroupCatalogMetadata>, sub2apiMain: boolean): string[] => {
  if (catalog.modelAvailability === 'unavailable') {
    return [sub2apiMain ? 'admin.groupCatalog.noAutomaticImport' : 'admin.groupCatalog.noModels']
  }
  const notices: string[] = []
  if (!catalog.categoryConfirmed) notices.push('admin.groupCatalog.categoryUnconfirmed')
  if (!catalog.modelAvailability) notices.push('admin.groupCatalog.availabilityUnconfirmed')
  return notices
}
