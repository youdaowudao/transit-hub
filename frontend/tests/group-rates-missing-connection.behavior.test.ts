// @vitest-environment jsdom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import GroupRatesView from '@/modules/admin/views/GroupRatesView.vue'
import type { GroupRate } from '@/modules/admin/types/groupRates'
import type { RealConnection } from '@/modules/admin/types/mySites'

const harness = vi.hoisted(() => ({
  calls: [] as string[],
  checkRealConnections: vi.fn(),
  listRealConnections: vi.fn(),
  realDisconnect: vi.fn(),
  realConnect: vi.fn(),
  getMySiteMappingOptions: vi.fn(),
  listGroupRates: vi.fn(),
  routerPush: vi.fn(),
  routerReplace: vi.fn(async () => undefined),
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
  useRouter: () => ({ push: harness.routerPush, replace: harness.routerReplace }),
}))

vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  return { useAdminAccounts: () => ({ currentAccount: ref({ id: 'workspace-c5', platform: 'sub2api' }) }) }
})

vi.mock('@/modules/admin/api/dashboardAdmin', () => ({
  getDashboardAdminStatus: vi.fn(async () => ({ platform: 'sub2api' })),
}))

vi.mock('@/modules/admin/api/upstream', () => ({
  listUpstreamSites: vi.fn(async () => []),
  listUpstreamSiteOptions: vi.fn(async () => ({ workspaceAdminAccountId: 'workspace-c5', items: [] })),
}))

vi.mock('@/modules/admin/api/groupRates', () => ({
  listGroupRates: harness.listGroupRates,
  listAllGroupRates: vi.fn(async () => []),
  listGroupRateHistory: vi.fn(async () => []),
  updateGroupRateType: vi.fn(async () => undefined),
}))

vi.mock('@/modules/admin/api/mySites', () => ({
  readOwnGroupRates: vi.fn(async (workspace: string) => ({ workspaceAdminAccountId: workspace, groups: [] })),
  checkRealConnections: harness.checkRealConnections,
  checkScopedRealConnections: harness.checkRealConnections,
  ScopedCheckApiError: class extends Error {},
  listRealConnections: harness.listRealConnections,
  listScopedRealConnections: async (...args: unknown[]) => ({ workspaceAdminAccountId: 'workspace-c5', items: await harness.listRealConnections(...args) }),
  listConnectionsNeedingAttention: vi.fn(async ({ mode }: { mode?: string }) => {
    const items = mode === 'maintenance' ? [{ connection: connections[1], reason: 'account_missing', detail: '上次核对时主站账号已不存在', lastSyncedAt: null }] : []
    return { workspaceAdminAccountId: 'workspace-c5', total: items.length, page: 1, pageSize: 30, totalPages: items.length, items }
  }),
  realDisconnect: harness.realDisconnect,
  getMySiteMappingOptions: harness.getMySiteMappingOptions,
  realConnect: harness.realConnect,
  realBind: vi.fn(),
  listAdminResources: vi.fn(async () => []),
  listUpstreamKeys: vi.fn(async () => []),
}))

const rates: GroupRate[] = [
  {
    siteId: 'site-active', siteName: '正常站点', groupId: 'active-group', groupName: '正常分组',
    type: 'openai', platform: 'sub2api', mapped: true, pricingMapped: true, deleted: false,
    currentMultiplier: 1, delta: 0, deltaPercent: 0, updatedAt: '2026-09-13T00:00:00Z',
  },
  {
    siteId: 'site-missing', siteName: '失效站点', groupId: 'missing-group', groupName: '失效分组',
    type: 'openai', platform: 'sub2api', mapped: false, pricingMapped: true, deleted: false,
    currentMultiplier: 2, delta: 0, deltaPercent: 0, updatedAt: '2026-09-13T00:00:00Z',
  },
]

const connections: RealConnection[] = [
  {
    id: 'connection-active', upstreamSiteId: 'site-active', upstreamGroupId: 'active-group', upstreamGroupName: '正常分组',
    upstreamKeyId: 'key-active', adminAccountId: 'account-active', adminAccountName: '正常账号', ownGroupIds: ['1'],
    groupType: 'openai', status: 'active', pricingMappingEnabled: true, canDeleteRemote: true, createdAt: '2026-09-13T00:00:00Z',
  },
  {
    id: 'connection-missing', upstreamSiteId: 'site-missing', upstreamGroupId: 'missing-group', upstreamGroupName: '失效分组',
    upstreamKeyId: 'key-missing', adminAccountId: 'account-missing', adminAccountName: '失效账号', ownGroupIds: ['2'],
    groupType: 'openai', status: 'missing', pricingMappingEnabled: true, canDeleteRemote: false, createdAt: '2026-09-13T00:00:00Z',
  },
]

const wrappers: VueWrapper[] = []

const deferred = <T>() => {
  let resolve!: (value: T | PromiseLike<T>) => void
  const promise = new Promise<T>(next => {
    resolve = next
  })
  return { promise, resolve }
}

const mountView = async () => {
  const wrapper = mount(GroupRatesView)
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

const rowByGroup = (wrapper: VueWrapper, group: string) => {
  const row = wrapper.findAll('tbody tr').find(candidate => candidate.text().includes(group))
  if (!row) throw new Error(`missing row ${group}`)
  return row
}

beforeEach(() => {
  harness.calls.splice(0)
  harness.checkRealConnections.mockReset().mockImplementation(async () => {
    harness.calls.push('check')
    const items = harness.listRealConnections.mock.results.at(-1)?.value ? await harness.listRealConnections.mock.results.at(-1)!.value : connections;
    return { workspaceAdminAccountId: 'workspace-c5', total: items.length, confirmedConnectionIds: items.map((item: RealConnection) => item.id), confirmedStatuses: Object.fromEntries(items.map((item: RealConnection) => [item.id, item.status || 'active'])), unconfirmedConnectionIds: [], changedConnectionIds: [], skippedConnectionIds: [], issues: [], storageUncertain: false }
  })
  harness.listRealConnections.mockReset().mockImplementation(async () => {
    harness.calls.push('connections')
    return connections
  })
  harness.realDisconnect.mockReset().mockResolvedValue(undefined)
  harness.realConnect.mockReset().mockResolvedValue(undefined)
  harness.getMySiteMappingOptions.mockReset().mockResolvedValue({ ownGroups: [], mappings: [] })
  harness.listGroupRates.mockReset().mockImplementation(async () => {
    harness.calls.push('rates')
    return {
      workspaceAdminAccountId: 'workspace-c5', items: rates, total: rates.length, page: 1, pageSize: 10, totalPages: 1,
      types: ['openai'], platforms: ['sub2api'], statusCounts: { all: 2, mapped: 1, unmapped: 1, deleted: 0 },
    }
  })
})

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
})

describe('group rates missing main account behavior', () => {
  it('loads locally before checking and keeps historical local cleanup in maintenance', async () => {
    const wrapper = await mountView()

    expect(harness.calls[0]).toBe('rates')
    expect(harness.calls.indexOf('rates')).toBeLessThan(harness.calls.indexOf('check'))
    expect(harness.calls.indexOf('connections')).toBeLessThan(harness.calls.indexOf('check'))

    const activeRow = rowByGroup(wrapper, '正常分组')
    expect(activeRow.text()).toContain('已对接')
    expect(activeRow.text()).not.toContain('主站账号已删除')

    const missingRow = rowByGroup(wrapper, '失效分组')
    expect(missingRow.text()).toContain('旧对接待清理')
    expect(missingRow.text()).not.toContain('已对接')
    expect(missingRow.text()).toContain('已用于调价')
    expect(missingRow.text()).not.toContain('清理本地失效对接')
    expect(missingRow.text()).not.toContain('主站账号已删除')

    await wrapper.findAll('button').find(button => button.text() === '查看已有对接')!.trigger('click')
    await flushPromises()
    await wrapper.get('[data-attention-connection-id="connection-missing"]').findAll('button').find(button => button.text() === '处理对接')!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('仅解除本地对接')
    expect(dialog.text()).not.toContain('删除账号和 Key')
    expect((dialog.get('input[type="checkbox"]').element as HTMLInputElement).checked).toBe(false)

    const confirm = dialog.findAll('button').find(button => button.text().trim() === '确定')
    if (!confirm) throw new Error('missing cleanup confirm button')
    await confirm.trigger('click')
    await flushPromises()
    expect(harness.realDisconnect).toHaveBeenCalledWith(expect.objectContaining({
      connectionId: 'connection-missing',
      mode: 'unlink',
      removePricingMapping: false,
      expectedConnection: expect.objectContaining({ adminAccountId: 'account-missing', status: 'missing' }),
    }))
    expect(harness.listGroupRates).toHaveBeenCalledTimes(3)
    expect(harness.listRealConnections).toHaveBeenCalledTimes(3)
  })

  it('allows only normal configuration after cleanup confirms the missing row', async () => {
    const wrapper = await mountView()
    const missingRow = rowByGroup(wrapper, '失效分组')
    expect(missingRow.text()).toContain('旧对接待清理')
    expect(missingRow.findAll('button').some(button => ['重新对接','配置对接'].includes(button.text().trim()))).toBe(false)
    harness.listRealConnections.mockResolvedValue([connections[0]!])
    harness.checkRealConnections.mockResolvedValueOnce({workspaceAdminAccountId:'workspace-c5',total:2,confirmedConnectionIds:connections.map(c=>c.id),confirmedStatuses:{'connection-active':'active','connection-missing':'missing'},unconfirmedConnectionIds:[],changedConnectionIds:[],skippedConnectionIds:[],issues:[],storageUncertain:false,cleanedConnectionIds:['connection-missing'],upstreamCleanupFailedCount:0})
    expect(rowByGroup(wrapper, '正常分组').text()).not.toContain('重新对接')
    await wrapper.findAll('button').find(b=>b.text().includes('刷新数据'))!.trigger('click'); await flushPromises()
    await rowByGroup(wrapper,'失效分组').findAll('button').find(b=>b.text().trim()==='配置对接')!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('配置 失效站点 · 失效分组')
    expect(dialog.text()).not.toContain('原调价映射仍保留')
    expect(harness.realDisconnect).not.toHaveBeenCalled()
    expect(harness.realConnect).not.toHaveBeenCalled()
  })

  it('reconnect checks the original page scope and does not release other unconfirmed rows', async () => {
    const response = (confirmed: RealConnection[]) => ({ workspaceAdminAccountId: 'workspace-c5', total: 2, confirmedConnectionIds: confirmed.map(c => c.id), confirmedStatuses: Object.fromEntries(confirmed.map(c => [c.id,c.status || 'active'])), unconfirmedConnectionIds: connections.filter(c=>!confirmed.includes(c)).map(c=>c.id), changedConnectionIds: [], skippedConnectionIds: [], issues: [], storageUncertain: false })
    harness.checkRealConnections.mockResolvedValueOnce(response([])).mockResolvedValueOnce(response([connections[1]!]))
    const wrapper=await mountView(); const active=()=>rowByGroup(wrapper,'正常分组').findAll('button').at(-1)!
    expect(active().element).toHaveProperty('disabled',true)
    await wrapper.findAll('button').find(b=>b.text().includes('刷新数据'))!.trigger('click');await flushPromises()
    expect(harness.checkRealConnections.mock.calls[1]![0]).toMatchObject({mode:'manual',groupRefs:expect.arrayContaining([{siteId:'site-active',groupId:'active-group',groupName:'正常分组'},{siteId:'site-missing',groupId:'missing-group',groupName:'失效分组'}])})
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(rowByGroup(wrapper,'失效分组').text()).not.toContain('配置对接')
    expect(active().element).toHaveProperty('disabled',true)
    expect(harness.realDisconnect).not.toHaveBeenCalled()
  })

  it.each(['failed','restored'] as const)('reconnect stays closed when the follow-up check is %s',async kind=>{
    const unconfirmed={workspaceAdminAccountId:'workspace-c5',total:2,confirmedConnectionIds:[],confirmedStatuses:{},unconfirmedConnectionIds:connections.map(c=>c.id),changedConnectionIds:[],skippedConnectionIds:[],issues:[],storageUncertain:false}
    harness.checkRealConnections.mockResolvedValueOnce(unconfirmed)
    if(kind==='failed')harness.checkRealConnections.mockRejectedValueOnce(new Error('主站暂时无法读取'))
    else harness.checkRealConnections.mockImplementationOnce(async()=>{
      const latest=[connections[0]!,{...connections[1]!,status:'active'}]
      harness.listRealConnections.mockResolvedValue(latest)
      return {...unconfirmed,confirmedConnectionIds:latest.map(c=>c.id),confirmedStatuses:Object.fromEntries(latest.map(c=>[c.id,'active'])),unconfirmedConnectionIds:[]}
    })
    const w=await mountView()
    await w.findAll('button').find(b=>b.text().includes('刷新数据'))!.trigger('click');await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(false);expect(harness.realConnect).not.toHaveBeenCalled();expect(harness.realDisconnect).not.toHaveBeenCalled()
    if(kind==='failed'){expect(w.text()).toContain('主站暂时无法读取');expect(rowByGroup(w,'正常分组').findAll('button').at(-1)!.element).toHaveProperty('disabled',true)}
    else{expect(rowByGroup(w,'失效分组').text()).toContain('已对接');expect(rowByGroup(w,'失效分组').text()).not.toContain('重新对接')}
  })

  it('prefers an active connection over a missing duplicate for the same target', async () => {
    harness.listRealConnections.mockResolvedValue([
      ...connections,
      {
        ...connections[1],
        id: 'connection-active-duplicate',
        status: 'active',
        canDeleteRemote: true,
      },
    ])

    const wrapper = await mountView()
    const duplicateRow = rowByGroup(wrapper, '失效分组')
    expect(duplicateRow.text()).toContain('已对接')
    expect(duplicateRow.text()).not.toContain('旧对接待清理')
  })

  it('reads locally before manual checking and requires reconfirmation after a lost result', async () => {
    const wrapper = await mountView()
    harness.calls.splice(0)
    harness.checkRealConnections.mockImplementationOnce(async () => {
      harness.calls.push('check')
      throw new Error('inventory unavailable')
    })

    const refresh = wrapper.findAll('button').find(button => button.text().includes('刷新数据'))
    if (!refresh) throw new Error('missing refresh button')
    await refresh.trigger('click')
    await flushPromises()

    expect(harness.calls[0]).toBe('rates')
    expect(harness.checkRealConnections).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain('刷新')
    const missingRow = rowByGroup(wrapper, '失效分组')
    expect(missingRow.text()).toContain('旧对接待清理')
    expect(missingRow.text()).not.toContain('清理本地失效对接')
    harness.checkRealConnections.mockRejectedValueOnce(new Error('inventory unavailable'))
    await refresh.trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.realConnect).not.toHaveBeenCalled()
  })

  it('keeps refresh locked until the refreshed connection snapshot finishes loading', async () => {
    const wrapper = await mountView()
    const pendingConnections = deferred<RealConnection[]>()
    harness.listRealConnections.mockImplementationOnce(async () => {
      harness.calls.push('connections')
      return pendingConnections.promise
    })

    const refresh = wrapper.findAll('button').find(button => button.text().includes('刷新数据'))
    if (!refresh) throw new Error('missing refresh button')
    await refresh.trigger('click')
    await flushPromises()

    expect(harness.checkRealConnections).toHaveBeenCalledTimes(1)
    expect((refresh.element as HTMLButtonElement).disabled).toBe(true)
    await refresh.trigger('click')
    expect(harness.checkRealConnections).toHaveBeenCalledTimes(1)

    pendingConnections.resolve(connections)
    await flushPromises()
    expect((refresh.element as HTMLButtonElement).disabled).toBe(false)
  })

  it('hides operation buttons and shows unknown status when a local reread fails', async () => {
    const wrapper = await mountView()
    harness.calls.splice(0)
    harness.listRealConnections.mockImplementationOnce(async () => {
      harness.calls.push('connections')
      throw new Error('connection list unavailable')
    })

    const refresh = wrapper.findAll('button').find(button => button.text().includes('刷新数据'))
    if (!refresh) throw new Error('missing refresh button')
    await refresh.trigger('click')
    await flushPromises()

    expect(harness.calls[0]).toBe('rates')
    expect(wrapper.text()).toContain('本页对接资料暂时无法读取')
    const activeRow = rowByGroup(wrapper, '正常分组')
    expect(activeRow.text()).not.toContain('已对接')
    expect(activeRow.text()).not.toContain('配置对接')
  })
})


describe('safe complete-disconnect rejection', () => {
  it('keeps sent-but-unconfirmed deletion accurate without claiming no request was sent', async () => {
    harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'), {
      adminResourceId: 'account-active', upstreamKeyId: 'key-active', reason: '',
    }))
    const wrapper = await mountView()
    const row = rowByGroup(wrapper, '正常分组')
    await row.findAll('button').at(-1)!.trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.get('input[value="full"]').setValue(true)
    await dialog.get('input[type="checkbox"]').setValue(false)
    await dialog.findAll('button').find(button => button.text().trim() === '确定')!.trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('账号删除尚未确认')
    expect(dialog.text()).toContain('Key 和本地记录已保留')
    expect(dialog.text()).toContain('主站账号编号 account-active')
    expect(dialog.text()).toContain('上游 Key 编号 key-active')
    expect(dialog.text()).not.toContain('当前操作未发送')
    expect(dialog.text()).not.toContain('有远端操作尚未完成核对')
    expect(dialog.text()).not.toContain('请稍后再试；持续出现时请查看分组健康页顶部提示。')
    expect(dialog.text()).not.toContain('最后一个可用账号')
    expect(dialog.get('input[value="full"]').element).toHaveProperty('checked', true)
    expect(dialog.get('input[type="checkbox"]').element).toHaveProperty('checked', false)
    expect(row.text()).toContain('已对接')
    expect(harness.realDisconnect).toHaveBeenCalledTimes(1)
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
  })

  it('describes pending protection without misidentifying the account', async () => {
    harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'), {
      adminResourceId: 'account-active', upstreamKeyId: 'key-active', reason: 'admin.connectionHealth.errors.remoteActionPending', groupId: '1', groupName: '正常分组',
    }))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').at(-1)!.trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.get('input[value="full"]').setValue(true)
    await dialog.get('input[type="checkbox"]').setValue(false)
    await dialog.findAll('button').find(button => button.text().trim() === '确定')!.trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('有远端操作尚未完成核对，当前操作未发送。请稍后再试；持续出现时请查看分组健康页顶部提示。')
    expect(dialog.text()).not.toContain('同一账号')
    expect(dialog.text()).not.toContain('该账号')
    expect(dialog.text()).not.toContain('最后一个可用账号')
    expect(dialog.text()).toContain('受保护分组：正常分组（1）')
    expect(dialog.get('input[value="full"]').element).toHaveProperty('checked', true)
    expect(dialog.get('input[type="checkbox"]').element).toHaveProperty('checked', false)
    expect(dialog.find('input[value="unlink"]').exists()).toBe(true)
    expect(rowByGroup(wrapper, '正常分组').text()).toContain('已对接')
    expect(harness.realDisconnect).toHaveBeenCalledWith({ connectionId: 'connection-active', mode: 'full', removePricingMapping: false })
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
    expect(harness.listGroupRates).toHaveBeenCalledTimes(2)
  })

  it('shows a fallback reason only once and preserves the local record', async () => {
    harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'), {
      adminResourceId: '101', upstreamKeyId: '207', reason: 'admin.mySites.errors.resourcesPendingVerification',
    }))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').at(-1)!.trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.get('input[value="full"]').setValue(true)
    await dialog.findAll('button').find(button => button.text().trim() === '确定')!.trigger('click')
    await flushPromises()
    expect(dialog.text().match(/账号删除尚未确认/g)).toHaveLength(1)
    expect(dialog.text()).toContain('Key 和本地记录已保留')
    expect(dialog.text()).not.toContain('账号、Key 和本地记录已保留')
    expect(dialog.text()).toContain('主站账号编号 101')
    expect(dialog.text()).toContain('上游 Key 编号 207')
    expect(rowByGroup(wrapper, '正常分组').text()).toContain('已对接')
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
  })

  it('keeps sent-but-unconfirmed compensation accurate and retains the creation selection', async () => {
    harness.listRealConnections.mockResolvedValue([])
    harness.getMySiteMappingOptions.mockResolvedValue({ ownGroups: [{ id: '10', groupName: '隔离分组', platform: 'openai', multiplier: 1 }], mappings: [] })
    harness.realConnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.compensationPendingVerification'), {
      adminResourceId: '101', upstreamKeyId: '207', reason: '',
    }))
    const wrapper = await mountView()
    const row = rowByGroup(wrapper, '正常分组')
    await row.findAll('button').find(button => button.text().includes('配置对接'))!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    const selection = dialog.findAll('label').find(label => label.text().includes('隔离分组'))!.get('input[type="checkbox"]')
    await selection.setValue(true)
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(dialog.text()).toContain('账号清理尚未确认')
    expect(dialog.text()).toContain('本地记录未保存')
    expect(dialog.text()).toContain('主站账号编号 101')
    expect(dialog.text()).toContain('上游 Key 编号 207')
    expect(dialog.text()).not.toContain('本地记录已保留')
    expect(dialog.text()).not.toContain('当前操作未发送')
    expect(dialog.text()).not.toContain('有远端操作尚未完成核对')
    expect(dialog.text()).not.toContain('请稍后再试；持续出现时请查看分组健康页顶部提示。')
    expect(dialog.text()).not.toContain('真实对接创建失败')
    expect(selection.element).toHaveProperty('checked', true)
    expect(row.text()).toContain('配置对接')
    expect(row.text()).not.toContain('已对接')
    expect(harness.realConnect).toHaveBeenCalledTimes(1)
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['admin.connectionHealth.errors.sub2apiGroupLastUsable', '最后一个可用账号'],
    ['admin.connectionHealth.errors.sub2apiInventoryIncomplete', '主站分组账号资料不完整'],
    ['admin.connectionHealth.testConfiguration.remoteActionPending', '对主站的上一次修改还没确认结果，需要核对主站后才能继续'],
    ['admin.mySites.errors.safeDeletionUnavailable', '安全删除服务暂不可用'],
  ])('retains the dialog, local connection and both modes for %s', async (key, reason) => {
    harness.realDisconnect.mockRejectedValueOnce(new Error(key))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').at(-1)!.trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.get('input[value="full"]').setValue(true)
    const confirm = dialog.findAll('button').find(button => button.text().trim() === '确定')!
    await confirm.trigger('click'); await flushPromises()
    expect(harness.realDisconnect).toHaveBeenCalledWith({ connectionId: 'connection-active', mode: 'full', removePricingMapping: true })
    expect(dialog.text()).toContain(reason)
    expect(dialog.text()).not.toContain('取消对接失败')
    expect(dialog.find('input[value="unlink"]').exists()).toBe(true)
    expect(dialog.find('input[value="full"]').exists()).toBe(true)
    expect(rowByGroup(wrapper, '正常分组').text()).toContain('已对接')
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
    expect(harness.listGroupRates).toHaveBeenCalledTimes(2)
  })

  it('shows retained resource numbers when deletion outcome is unknown', async () => {
    harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'), { adminResourceId: '101', upstreamKeyId: '207', reason: 'admin.connectionHealth.errors.sub2apiGroupLastUsable', groupId: '10', groupName: '隔离分组' }))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').at(-1)!.trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.get('input[value="full"]').setValue(true)
    await dialog.findAll('button').find(button => button.text().trim() === '确定')!.trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('账号删除尚未确认')
    expect(dialog.text()).toContain('最后一个可用账号')
    expect(dialog.text()).toContain('受保护分组：隔离分组（10）')
    expect(dialog.text()).toContain('主站账号编号 101')
    expect(dialog.text()).toContain('上游 Key 编号 207')
    expect(rowByGroup(wrapper, '正常分组').text()).toContain('已对接')
    expect(harness.listGroupRates).toHaveBeenCalledTimes(2)
  })
})

describe('safe real-connect compensation rejection', () => {
  it.each([
    ['admin.mySites.errors.accountCreationPendingVerification', '', '账号创建结果尚未确认', '主站账号编号 —'],
    ['admin.mySites.errors.upstreamKeyCleanupPendingVerification', '101', '主站账号已删除', '主站账号编号 101'],
  ])('describes unsaved local records and retained keys accurately: %s', async (key, adminResourceId, status, resource) => {
    harness.listRealConnections.mockResolvedValue([])
    harness.getMySiteMappingOptions.mockResolvedValue({ ownGroups: [{ id: '10', groupName: '隔离分组', platform: 'openai', multiplier: 1 }], mappings: [] })
    harness.realConnect.mockRejectedValueOnce(Object.assign(new Error(key), { adminResourceId, upstreamKeyId: '207', reason: '' }))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').find(button => button.text().includes('配置对接'))!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.findAll('label').find(label => label.text().includes('隔离分组'))!.get('input[type="checkbox"]').setValue(true)
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(dialog.text()).toContain(status)
    expect(dialog.text()).toContain('本地记录未保存')
    expect(dialog.text()).toContain(resource)
    expect(dialog.text()).toContain('待核对资源：账号（名称暂未读到）')
    expect(dialog.text()).toContain('上游 Key 编号 207')
    expect(dialog.text()).not.toContain('本地记录已保留')
    expect(dialog.text()).not.toContain('账号删除尚未确认')
    expect(dialog.text()).not.toContain('真实对接创建失败')
    expect(harness.realDisconnect).not.toHaveBeenCalled()
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['admin.connectionHealth.errors.sub2apiGroupLastUsable', '最后一个可用账号'],
    ['admin.connectionHealth.errors.remoteActionPending', '有远端操作尚未完成核对，当前操作未发送。请稍后再试；持续出现时请查看分组健康页顶部提示。'],
  ])('shows retained resources and keeps the connector on compensation failure: %s', async (reason, text) => {
    harness.listRealConnections.mockResolvedValue([])
    harness.getMySiteMappingOptions.mockResolvedValue({
      ownGroups: [{ id: '10', groupName: '隔离分组', platform: 'openai', multiplier: 1 }], mappings: [],
    })
    harness.realConnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.compensationPendingVerification'), {
      adminResourceId: '101', upstreamKeyId: '207', reason, groupId: '10', groupName: '隔离分组',
    }))
    const wrapper = await mountView()
    const row = rowByGroup(wrapper, '正常分组')
    await row.findAll('button').find(button => button.text().includes('配置对接'))!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.findAll('label').find(label => label.text().includes('隔离分组'))!.get('input[type="checkbox"]').setValue(true)
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(harness.realConnect).toHaveBeenCalledTimes(1)
    expect(harness.realConnect).toHaveBeenCalledWith(expect.objectContaining({ ownGroupIds: ['10'], operationId: expect.any(String) }), expect.any(String))
    expect(dialog.text()).toContain('账号清理尚未确认')
    expect(dialog.text()).toContain('本地记录未保存')
    expect(dialog.text()).not.toContain('本地记录已保留')
    expect(dialog.text()).toContain(text)
    if (reason === 'admin.connectionHealth.errors.remoteActionPending') {
      expect(dialog.text()).not.toContain('同一账号')
      expect(dialog.text()).not.toContain('该账号')
      expect(dialog.text()).not.toContain('最后一个可用账号')
    }
    expect(dialog.text()).toContain('受保护分组：隔离分组（10）')
    expect(dialog.text()).toContain('主站账号编号 101')
    expect(dialog.text()).toContain('上游 Key 编号 207')
    expect(dialog.text()).not.toContain('真实对接创建失败')
    expect(row.text()).toContain('配置对接')
    expect(row.text()).not.toContain('已对接')
    expect(dialog.get('input[type="checkbox"]').element).toHaveProperty('checked', true)
    expect(harness.realDisconnect).not.toHaveBeenCalled()
    expect(harness.listRealConnections).toHaveBeenCalledTimes(2)
    expect(harness.listGroupRates).toHaveBeenCalledTimes(2)
  })

  it('keeps an unrecognized create result pending and prohibits a new operation retry', async () => {
    harness.listRealConnections.mockResolvedValue([])
    harness.getMySiteMappingOptions.mockResolvedValue({ ownGroups: [{ id: '10', groupName: '隔离分组', platform: 'openai', multiplier: 1 }], mappings: [] })
    harness.realConnect.mockRejectedValueOnce(new Error('unrecognized-create-error'))
    const wrapper = await mountView()
    await rowByGroup(wrapper, '正常分组').findAll('button').find(button => button.text().includes('配置对接'))!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    await dialog.findAll('label').find(label => label.text().includes('隔离分组'))!.get('input[type="checkbox"]').setValue(true)
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(dialog.text()).toContain('未取得可信的导入结果')
    expect(dialog.text()).toContain('勿再次导入')
    expect(dialog.get('button[type="submit"]').element).toHaveProperty('disabled', true)
    expect(dialog.text()).not.toContain('真实对接创建失败')
    expect(dialog.text()).not.toContain('待核对资源')
    expect(dialog.text()).not.toContain('unrecognized-create-error')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
  })
})

describe('accurate retained account name', () => {
  it.each(['account-active','other-account',''])('uses frozen name only for an exact retained account match: %s', async adminResourceId => {
    harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'),{adminResourceId,upstreamKeyId:'207',reason:''}))
    const wrapper=await mountView()
    await rowByGroup(wrapper,'正常分组').findAll('button').at(-1)!.trigger('click')
    const d=wrapper.get('[role="dialog"]')
    await d.get('input[value="full"]').setValue(true)
    await d.findAll('button').find(b=>b.text().trim()==='确定')!.trigger('click');await flushPromises()
    expect(d.text()).toContain(adminResourceId==='account-active'?'待核对资源：账号「正常账号」（主站账号编号 account-active）':'待核对资源：账号（名称暂未读到）（主站账号编号')
    expect(d.text()).toContain('上游 Key 编号 207')
    expect(d.text()).toContain('Key 和本地记录已保留')
    expect(d.text()).not.toContain('待核对资源：主站账号')
    if(adminResourceId!=='account-active')expect(d.text()).not.toContain('账号「正常账号」')
    expect(d.get('input[value="full"]').element).toHaveProperty('checked',true)
  })
})

it('cannot treat two empty resource identities as a trusted account-name match', async () => {
  harness.listRealConnections.mockResolvedValue(connections.map(item => item.id === 'connection-active' ? { ...item, adminAccountId: '' } : item))
  harness.realDisconnect.mockRejectedValueOnce(Object.assign(new Error('admin.mySites.errors.resourcesPendingVerification'), { adminResourceId: '', upstreamKeyId: '207', reason: '' }))
  const wrapper = await mountView()
  await rowByGroup(wrapper, '正常分组').findAll('button').at(-1)!.trigger('click')
  const d = wrapper.get('[role="dialog"]')
  await d.findAll('button').find(b => b.text().trim() === '确定')!.trigger('click'); await flushPromises()
  expect(d.text()).toContain('待核对资源：账号（名称暂未读到）（主站账号编号 —）')
  expect(d.text()).not.toContain('账号「正常账号」')
  expect(d.text()).toContain('Key 和本地记录已保留')
})
