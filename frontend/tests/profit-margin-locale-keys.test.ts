import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

import { te } from '@/locales'

const read = (path: string) => readFileSync(join(process.cwd(), path), 'utf8')

// 分组利润和利润率对比用到的所有文案 key 都必须存在：缺 key 时页面会直接显示 key 字符串。
const sources = [
  'src/modules/admin/components/dashboard/GroupProfitBreakdown.vue',
  'src/modules/admin/components/dashboard/GroupProfitIssues.vue',
  'src/modules/admin/components/dashboard/MarginChange.vue',
  'src/modules/admin/utils/groupProfitBreakdown.ts',
  'src/modules/admin/views/DashboardView.vue',
]

const ISSUE_KINDS = [
  'unlinked_key_cost', 'duplicate_connection', 'duplicate_connection_same_group', 'cost_without_usage', 'share_estimated',
  'site_unsplittable', 'site_unsplittable_history_failed', 'site_cost_missing', 'account_read_failed', 'merged_key_unsplittable', 'multi_key_pool',
]

describe('profit and margin locale keys', () => {
  it.each(sources)('every literal admin.dashboard key used in %s exists', (path) => {
    const source = read(path)
    const keys = [...source.matchAll(/'(admin\.dashboard\.(?:groups|margin)\.[A-Za-z0-9_.]+)'/g)].map((match) => match[1])
    expect(keys.length).toBeGreaterThanOrEqual(0)
    for (const key of new Set(keys)) {
      // 以“.”结尾的是动态 key 的前缀（例如 issue.），由下面的专门用例逐项检查。
      if (key.endsWith('.')) continue
      expect(te(key), `缺少文案 ${key}`).toBe(true)
    }
  })

  it('every registration reminder kind has its text', () => {
    for (const kind of ISSUE_KINDS) expect(te(`admin.dashboard.groups.profit.issue.${kind}`), kind).toBe(true)
  })

  it('every key used by the margin block via t() exists', () => {
    const source = read('src/modules/admin/components/dashboard/MarginChange.vue')
    const keys = [...source.matchAll(/t\('(admin\.dashboard\.margin\.[A-Za-z0-9_.]+)'/g)].map((match) => match[1])
    expect(keys.length).toBeGreaterThan(20)
    for (const key of new Set(keys)) expect(te(key), `缺少文案 ${key}`).toBe(true)
  })
})
