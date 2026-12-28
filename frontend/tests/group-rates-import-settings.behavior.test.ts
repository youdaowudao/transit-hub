// @vitest-environment jsdom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import GroupRatesView from '@/modules/admin/views/GroupRatesView.vue'
import * as localeFns from '@/locales'
import { realConnect } from '@/modules/admin/api/mySites'
import type { RealConnectRequest } from '@/modules/admin/types/mySites'

const harness = vi.hoisted(() => ({
  currentAccount: null as any,
  requests: [] as RealConnectRequest[],
  bindings: [] as Record<string, unknown>[],
  importResponse: null as any,
  mappingResponse: null as any,
  connectionResponse: null as any,
  listGroupRates: vi.fn(),
  platform: 'sub2api',
  dashboardFailure: false,
  bindingResponse: null as any,
  keyResponse: null as any,
  resourceResponse: null as any,
}))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }), useRouter: () => ({ push: vi.fn(), replace: vi.fn(async () => undefined) }) }))
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  harness.currentAccount = ref({ id: 'workspace-c5', displayName: 'C5 隔离工作区', platform: 'sub2api' })
  return { useAdminAccounts: () => ({ currentAccount: harness.currentAccount }) }
})
vi.mock('@/modules/auth/api/auth', () => ({ getAccessToken: () => null, handleAuthExpired: vi.fn(), isUnauthorizedApiResponse: (status: number) => status === 401, authUnauthorizedErrorKey: 'auth.errors.unauthorized' }))
vi.mock('@/modules/admin/api/dashboardAdmin', () => ({ getDashboardAdminStatus: vi.fn(async () => { if (harness.dashboardFailure) throw new Error('dashboard failed'); return { platform: harness.platform } }) }))
vi.mock('@/modules/admin/api/upstream', () => ({ listUpstreamSiteOptions: vi.fn(async () => ({ workspaceAdminAccountId: (harness.currentAccount.value?.id ?? ''), items: [] })) }))
vi.mock('@/modules/admin/api/groupRates', () => ({ listGroupRates: harness.listGroupRates, listAllGroupRates: vi.fn(async () => []), listGroupRateHistory: vi.fn(async () => []), updateGroupRateType: vi.fn() }))

const rate = { siteId: 'site-c5', siteName: 'C5 上游', groupId: '21', groupName: 'C5 上游组', type: 'openai', platform: 'sub2api', mapped: false, currentMultiplier: 1, delta: 0, deltaPercent: 0, deleted: false, updatedAt: '2026-10-07T00:00:00Z' }
const groups = [
  { id: '10', groupName: '表单分组甲', platform: 'openai', multiplier: 1 },
  { id: '11', groupName: '表单分组乙', platform: 'openai', multiplier: 1 },
  { id: '12', groupName: 'Gemini 分组', platform: 'gemini', multiplier: 1 },
  { id: '20', groupName: 'Grok 分组甲', platform: 'grok', multiplier: 1 },
  { id: '21', groupName: 'Grok 分组乙', platform: 'grok', multiplier: 1 },
]
const rows = (type = 'openai') => ({ workspaceAdminAccountId: (harness.currentAccount.value?.id ?? ''), items: [{ ...rate, type }], total: 1, page: 1, pageSize: 10, totalPages: 1, types: ['openai', 'gemini'], platforms: ['sub2api'] })
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status })
const success = (req: RealConnectRequest) => ({
  workspaceAdminAccountId: 'workspace-c5', configurationStatus: 'confirmed',
  connection: {
    id: 'c'.repeat(32), upstreamSiteId: req.upstreamSiteId, upstreamGroupId: req.upstreamGroupId, upstreamGroupName: req.upstreamGroupName,
    adminAccountId: '101', adminAccountName: '本地记录名称', upstreamKeyId: '207', ownGroupIds: req.ownGroupIds,
    groupType: req.groupType, adminPlatform: 'sub2api', status: 'active', createdAt: '2026-10-07T00:00:00Z',
    ownGroupNames: ['主站确认甲', '主站确认乙'], pricingMappingEnabled: true, canDeleteRemote: true, provisioningMode: 'managed',
  },
  configuration: {
    observation: 'creation', adminAccountId: '101', name: '主站读回名称', platform: req.groupType,
    priority: req.accountSettings?.priority ?? 100, concurrency: req.accountSettings?.concurrency ?? 50,
    passthrough: req.accountSettings?.passthrough ?? false, poolMode: req.accountSettings?.poolMode ?? true,
    upstreamBillingProbeEnabled: req.accountSettings?.upstreamBillingProbeEnabled ?? true,
    ownGroups: req.ownGroupIds.map(id => ({ id, name: id === '10' ? '主站确认甲' : '主站确认乙' })),
    modelState: req.accountSettings?.passthrough ? 'not_required' : 'synced',
    models: req.accountSettings?.passthrough ? [] : ['live-c5-model-a', 'live-c5-model-b'],
  },
})
const failure = (changes: Record<string, unknown> = {}) => ({ message: 'admin.mySites.errors.importModelSyncFailed', stage: 'model_sync', cleanup: 'confirmed', retryAllowed: true, upstreamKeyId: '207', upstreamResourceName: 'C5-isolated-key', ...changes })
const deferred = <T>() => { let resolve!: (value: T) => void; const promise = new Promise<T>(next => { resolve = next }); return { resolve, promise } }
const wrappers: VueWrapper[] = []
const openView = async (type = 'openai', upstreamPlatform = rate.platform) => {
  harness.listGroupRates.mockImplementation(async () => ({ ...rows(type), items: rows(type).items.map(item => ({...item, platform:upstreamPlatform})), platforms:[upstreamPlatform] }))
  const wrapper = mount(GroupRatesView, { attachTo: document.body })
  wrappers.push(wrapper)
  await flushPromises()
  await wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.trigger('click')
  await flushPromises()
  return wrapper
}
const dialog = (wrapper: VueWrapper) => wrapper.get('[role="dialog"]')
const chooseGroup = async (wrapper: VueWrapper, name = '表单分组甲') => {
  await dialog(wrapper).findAll('label').find(label => label.text().includes(name))!.get('input[type="checkbox"]').setValue(true)
}
const submit = async (wrapper: VueWrapper) => { await dialog(wrapper).get('form').trigger('submit'); await flushPromises() }
const chooseReuse = async (wrapper: VueWrapper) => { await dialog(wrapper).findAll('button').find(b=>b.text().trim()==='使用已有 Key')!.trigger('click'); await dialog(wrapper).findAll('button').find(b=>b.text().trim()==='使用已有账号')!.trigger('click'); await flushPromises() }
const submitButton = (wrapper: VueWrapper) => dialog(wrapper).get('button[type="submit"]')

beforeEach(() => {
  harness.currentAccount.value = { id: 'workspace-c5', displayName: 'C5 隔离工作区', platform: 'sub2api' }
  harness.platform = 'sub2api'
  harness.dashboardFailure = false
  harness.bindingResponse = async (req: RealConnectRequest) => { const result = success(req); return json({ ...result, connection: {...result.connection, ownGroupIds: [req.adminGroupId!], provisioningMode: req.upstreamKeyId ? 'existing' : 'managed_key', canDeleteRemote: false}, configuration: {...result.configuration, observation: 'current', ownGroups: [{id: req.adminGroupId!,name: '主站已有分组'}], modelState: 'current_unrestricted', models: []} }) }
  harness.keyResponse = async () => json([{ id: '207', name: '既有 Key', status: 'active', groupId: '21', groupName: 'C5 上游组' }])
  harness.resourceResponse = async () => json([{ id: '101', name: '既有主站账号', platform: 'openai', type: 'apikey', status: 'active', groupIds: ['10'] }])
  harness.requests.splice(0)
  harness.bindings.splice(0)
  harness.listGroupRates.mockReset().mockImplementation(async () => rows())
  harness.importResponse = async (req: RealConnectRequest) => json(success(req))
  harness.mappingResponse = async () => json({ ownGroups: groups, mappings: [] })
  harness.connectionResponse = async () => json([])
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit = {}) => {
    if (String(url).includes('/my-sites/own-group-rates')) return json({ workspaceAdminAccountId: new URL(String(url), 'http://local').searchParams.get('workspaceAdminAccountId'), groups: [] })
    if (url === '/api/my-sites/real-connect') {
      const request = JSON.parse(String(options.body))
      if (request.adminResourceId) { harness.bindings.push(request); return harness.bindingResponse(request) }
      harness.requests.push(request)
      return harness.importResponse(request)
    }
    if (url === '/api/my-sites/real-bind') { harness.bindings.push(JSON.parse(String(options.body))); return harness.bindingResponse() }
    if (url === '/api/my-sites/real-connections/check-scoped') return json({ workspaceAdminAccountId: (harness.currentAccount.value?.id ?? ''), total: 0, confirmedConnectionIds: [], unconfirmedConnectionIds: [], skippedConnectionIds: [], changedConnectionIds: [], confirmedStatuses: {}, issues: [], storageUncertain: false })
    if (url === '/api/my-sites/real-connections/list-scoped') { const response = await harness.connectionResponse(); if (!response.ok) return response; return json({ workspaceAdminAccountId: (harness.currentAccount.value?.id ?? ''), items: await response.json() }) }
    if (url === '/api/my-sites/mapping-options') return harness.mappingResponse()
    if (url.startsWith('/api/my-sites/upstream-keys?')) return harness.keyResponse()
    if (url.startsWith('/api/my-sites/admin-resources?')) return harness.resourceResponse()
    throw new Error('unexpected test endpoint')
  }))
})
afterEach(() => { for (const wrapper of wrappers.splice(0)) wrapper.unmount(); vi.unstubAllGlobals(); vi.restoreAllMocks(); document.body.innerHTML = '' })

describe('C5 actual API to group-rates import component', () => {
  it.each(['configuration-status-array', 'connection-status-array'])('C5 RED rejects coerced top-level success enums as pending: %s', async variant => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result: any = success(req)
      if (variant === 'configuration-status-array') result.configurationStatus = ['confirmed']
      else result.connection.status = ['active']
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(true)
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })

  it('C5 RED does not confirm a coerced observation that bypasses creation constraints', async () => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result: any = success(req)
      result.configuration = { ...result.configuration, observation: ['creation'], priority: 0, concurrency: 2000, ownGroups: [], modelState: 'current_unrestricted', models: [] }
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('配置暂无法读取')
    expect(dialog(wrapper).get('[data-import-success]').text()).not.toContain('主站配置已确认')
    expect(dialog(wrapper).get('[data-import-success]').text()).not.toContain('当前未限制模型')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })

  it('shows all defaults and the Priority explanation, submits both selected groups once and closes after a confirmed creation', async () => {
    const wrapper = await openView()
    expect(dialog(wrapper).get('#import-priority').element).toHaveProperty('value', '100')
    expect(dialog(wrapper).get('[data-import-priority-explain]').text()).toBe('这里的“自动 / 人工”与自动答题无关，只决定导入时写入主站的 Priority 范围：自动填 10 及以上，人工填 1–9。导入后调度站是否探活、是否调整这个数字，以“分组健康”里该分组的策略和页面显示为准。')
    expect(dialog(wrapper).get('#import-concurrency').element).toHaveProperty('value', '50')
    expect(dialog(wrapper).get('[role="switch"][aria-label="透传"]').attributes('aria-checked')).toBe('false')
    expect(dialog(wrapper).get('[role="switch"][aria-label="Pool Mode"]').attributes('aria-checked')).toBe('true')
    expect(dialog(wrapper).get('[role="switch"][aria-label="自动探测上游声明倍率"]').attributes('aria-checked')).toBe('true')
    await chooseGroup(wrapper); await chooseGroup(wrapper, '表单分组乙')
    await submit(wrapper)
    expect(harness.requests).toHaveLength(1)
    expect(harness.requests[0]).toMatchObject({ ownGroupIds: ['10', '11'], groupType: 'openai', accountSettings: { priorityMode: 'automatic', priority: 100, concurrency: 50, passthrough: false, poolMode: true, upstreamBillingProbeEnabled: true } })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('导入已完成')
    expect(wrapper.text()).not.toContain('列表刷新失败')
    expect(wrapper.text()).not.toContain('真实对接创建失败')
    expect(wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.element).toHaveProperty('disabled', false)
  })

  it.each([
    { field: 'configurationStatus', value: ['unavailable'], outcome: 'pending' },
    { field: 'connection.status', value: ['missing'], outcome: 'pending' },
    { field: 'connection.groupType', value: ['openai'], outcome: 'pending' },
    { field: 'connection.adminPlatform', value: ['sub2api'], outcome: 'pending' },
    { field: 'configuration.observation', value: ['current'], outcome: 'unavailable' },
    { field: 'configuration.modelState', value: ['synced'], outcome: 'unavailable' },
    { field: 'configuration.platform', value: ['openai'], outcome: 'unavailable' },
    { field: 'configuration.observation', value: { value: 'creation' }, outcome: 'unavailable' },
  ])('keeps malformed $field in its safe $outcome outcome', async ({ field, value, outcome }) => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result: any = success(req)
      const [parent, member] = field.split('.')
      if (member) result[parent][member] = value
      else result[parent] = value
      if (field === 'configuration.observation' && Array.isArray(value) && value[0] === 'current') result.configuration.modelState = 'current_whitelist'
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    if (outcome === 'pending') {
      expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(true)
      expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
      expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    } else {
      expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
      const summary = dialog(wrapper).get('[data-import-success]').text()
      expect(summary).toContain('配置暂无法读取')
      expect(summary).not.toContain('主站配置已确认')
      expect(summary).not.toContain('当前白名单')
      expect(summary).not.toContain('已由主站同步')
      expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    }
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })

  it('edits manual and automatic Priority independently and sends all explicit off switches', async () => {
    const wrapper = await openView()
    await dialog(wrapper).get('#import-priority').setValue('345')
    await dialog(wrapper).findAll('button').find(button => button.text() === '人工')!.trigger('click')
    expect(dialog(wrapper).get('#import-priority').element).toHaveProperty('value', '1')
    await dialog(wrapper).get('#import-priority').setValue('7')
    await dialog(wrapper).findAll('button').find(button => button.text() === '自动')!.trigger('click')
    expect(dialog(wrapper).get('#import-priority').element).toHaveProperty('value', '345')
    await dialog(wrapper).findAll('button').find(button => button.text() === '人工')!.trigger('click')
    await dialog(wrapper).get('#import-priority').setValue('7')
    await dialog(wrapper).get('#import-concurrency').setValue('123')
    await dialog(wrapper).get('[aria-label="Pool Mode"]').trigger('click')
    await dialog(wrapper).get('[aria-label="自动探测上游声明倍率"]').trigger('click')
    await chooseGroup(wrapper); await submit(wrapper)
    expect(harness.requests[0].accountSettings).toEqual({ priorityMode: 'manual', priority: 7, concurrency: 123, passthrough: false, poolMode: false, upstreamBillingProbeEnabled: false })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each([['#import-priority', ''], ['#import-priority', '1.5'], ['#import-priority', '9'], ['#import-priority', '2147483648'], ['#import-concurrency', ''], ['#import-concurrency', '1.5'], ['#import-concurrency', '0'], ['#import-concurrency', '1001']])('blocks invalid numeric input %s=%s without sending a request', async (selector, value) => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get(selector).setValue(value)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    expect(dialog(wrapper).get(selector).attributes('aria-invalid')).toBe('true')
    await submit(wrapper)
    expect(harness.requests).toHaveLength(0)
  })

  it('requires an unknown platform, clears other-type selections and never restores hidden passthrough true', async () => {
    const wrapper = await openView('')
    expect(dialog(wrapper).text()).not.toContain('表单分组甲')
    const selector = dialog(wrapper).findAll('select').find(select => select.text().includes('请选择分组类型'))!
    await selector.setValue('openai'); await chooseGroup(wrapper)
    await dialog(wrapper).get('[aria-label="透传"]').trigger('click')
    expect(dialog(wrapper).get('[aria-label="透传"]').attributes('aria-checked')).toBe('true')
    await selector.setValue('gemini')
    expect(dialog(wrapper).find('[aria-label="透传"]').exists()).toBe(false)
    expect(dialog(wrapper).text()).toContain('不符合新平台的已选分组已移除')
    expect(dialog(wrapper).text()).toContain('同步失败仍可导入')
    await selector.setValue('openai')
    expect(dialog(wrapper).get('[aria-label="透传"]').attributes('aria-checked')).toBe('false')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await chooseGroup(wrapper); await submit(wrapper)
    expect(harness.requests[0]).toMatchObject({ ownGroupIds: ['10'], accountSettings: { passthrough: false } })
  })

  it('registers an existing account by request without selecting or changing a credential', async () => {
    harness.bindingResponse = async (req: RealConnectRequest) => {
      const result = success(req)
      return json({ ...result, configurationStatus: 'unavailable', configuration: undefined,
        connection: { ...result.connection, provisioningMode: 'existing', canDeleteRemote: false, ownGroupIds: ['10'] } })
    }
    const wrapper = await openView()
    await dialog(wrapper).findAll('button').find(b => b.text().trim() === '取消')!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find(b => b.text().trim() === '按请求号登记')!.trigger('click')
    await flushPromises()
    await dialog(wrapper).get('#existing-admin-group').setValue('10')
    await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
    expect(dialog(wrapper).text()).not.toContain('确认必要时更换')
    expect(dialog(wrapper).text()).not.toContain('新建 Key')
    await submit(wrapper)
    expect(harness.bindings).toHaveLength(1)
    expect(harness.bindings[0]).toEqual(expect.objectContaining({ verifyByRequest: true, adminResourceId: '101', replaceAdminCredential: false, addToPricingMapping: false }))
    expect(harness.bindings[0]).not.toHaveProperty('upstreamKeyId')
    expect(harness.requests).toHaveLength(0)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('请求号已核对')
  })
  it('keeps binding existing resources free of new account settings and resets settings on return', async () => {
    const wrapper = await openView()
    await dialog(wrapper).get('#import-concurrency').setValue('123')
    await chooseReuse(wrapper)
    expect(dialog(wrapper).find('#import-concurrency').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-priority-explain]').exists()).toBe(false)
    await dialog(wrapper).get('input[type="radio"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).findAll('input[type="radio"]').at(-1)!.setValue(true)
    await submit(wrapper)
    expect(harness.bindings).toHaveLength(1)
    expect(harness.bindings[0]).not.toHaveProperty('accountSettings')
    expect(harness.requests).toHaveLength(0)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('主站已有分组')
    await dialog(wrapper).findAll('button').find(b=>b.text().trim()==='完成')!.trigger('click'); await flushPromises()
    await wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.trigger('click'); await flushPromises()
    expect(dialog(wrapper).get('#import-concurrency').element).toHaveProperty('value', '50')
  })

  it('locks duplicate submits, switches and every close path until completion', async () => {
    const pending = deferred<Response>(); harness.importResponse = () => pending.promise
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(dialog(wrapper).text()).toContain('正在导入并配置主站')
    expect(dialog(wrapper).get('#import-concurrency').element).toHaveProperty('disabled', true)
    await dialog(wrapper).get('form').trigger('submit')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(harness.requests).toHaveLength(1)
    pending.resolve(json(success(harness.requests[0]))); await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.requests).toHaveLength(1)
  })

  it('C5 RED unlocks an explicitly retryable response after a real pending render without editing inputs', async () => {
    const response = deferred<Response>()
    harness.importResponse = () => response.promise
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    expect(dialog(wrapper).get('#import-concurrency').element).toHaveProperty('disabled', true)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
    response.resolve(json(failure({ reason: 'admin.upstream.errors.networkTimeout' }), 502))
    await flushPromises()
    expect(dialog(wrapper).find('[data-import-failure]').exists()).toBe(true)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).get('#import-concurrency').element).toHaveProperty('disabled', false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', false)
    const operationId = harness.requests[0].operationId
    harness.importResponse = async (req: RealConnectRequest) => json(success(req))
    await submit(wrapper)
    expect(harness.requests).toHaveLength(2)
    expect(harness.requests[1].operationId).not.toBe(operationId)
  })

  it('propagates a real model-sync failure, confirmed cleanup and safe reason, allowing only an explicit new-operation retry', async () => {
    harness.importResponse = async () => json(failure({ reason: 'admin.upstream.errors.networkTimeout' }), 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('未创建主站账号')
    expect(dialog(wrapper).text()).toContain('本次资源清理已确认')
    expect(dialog(wrapper).text()).toContain('207')
    expect(dialog(wrapper).text()).toContain('C5-isolated-key')
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', false)
    const operationId = harness.requests[0].operationId
    harness.importResponse = async (req: RealConnectRequest) => json(success(req))
    await submit(wrapper)
    expect(harness.requests).toHaveLength(2)
    expect(harness.requests[1].operationId).not.toBe(operationId)
  })

  it.each(['retained', 'pending'])('retains real failure resource IDs and blocks retry for cleanup=%s', async cleanup => {
    harness.importResponse = async () => json(failure({ cleanup, retryAllowed: false, adminResourceId: '101', reason: 'admin.connectionHealth.errors.sub2apiGroupLastUsable', groupId: '10', groupName: '受保护组' }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('主站账号编号 101')
    expect(dialog(wrapper).text()).toContain('上游 Key 编号 207')
    expect(dialog(wrapper).text()).toContain('受保护分组：受保护组（10）')
    expect(dialog(wrapper).text()).toContain('最后一个可用账号')
    expect(dialog(wrapper).text()).toContain('勿再次导入')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
  })

  it('retains only the known generated name when an upstream Key ID was never confirmed', async () => {
    harness.importResponse = async () => json(failure({ message: 'admin.mySites.errors.importUpstreamKeyFailed', stage: 'upstream_key', cleanup: 'retained', retryAllowed: false, upstreamKeyId: '' }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('C5-isolated-key')
    expect(dialog(wrapper).text()).toContain('主站账号编号 尚未取得')
    expect(dialog(wrapper).text()).toContain('上游 Key 编号 尚未取得')
    expect(dialog(wrapper).text()).not.toContain('清理已确认')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })

  it('names the upstream Key step without implying that lookup failed during creation', async () => {
    const message = 'admin.mySites.errors.importUpstreamKeyFailed'
    harness.importResponse = async () => json(failure({
      message, stage: 'upstream_key', cleanup: 'retained', retryAllowed: false, upstreamKeyId: '',
      diagnostics: [{ stage: 'upstream_key', target: 'upstream', message, detail: '查找新建 Key 编号时失败。上游要求跳转，本次没有跟随。', httpStatus: 307 }],
    }), 409)
    const wrapper = await openView('openai', 'newapi')
    await chooseGroup(wrapper)
    await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('失败步骤：获取上游 Key')
    expect(text).toContain('查找新建 Key 编号时失败。')
    expect(text).not.toContain('失败步骤：创建上游 Key')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })

  it.each(['network', 'read', 'malformed', 'missing-contract', 'conflicting-retry', 'bad-id', 'wrong-workspace', 'wrong-platform', 'missing-connection', 'invalid-status', 'old-backend'])('keeps %s without a trustworthy completion or retry contract pending', async variant => {
    harness.importResponse = async (req: RealConnectRequest) => {
      if (variant === 'network') throw new TypeError('network disconnected')
      if (variant === 'read') return { ok: true, status: 200, text: async () => { throw new TypeError('response disconnected') } }
      if (variant === 'malformed') return new Response('{', { status: 502 })
      if (variant === 'missing-contract') return json({ message: 'admin.mySites.errors.importModelSyncFailed' }, 502)
      if (variant === 'conflicting-retry') return json(failure({ cleanup: 'retained', retryAllowed: true }), 409)
      const result = success(req)
      if (variant === 'bad-id') result.connection.id = '..'
      if (variant === 'wrong-workspace') result.workspaceAdminAccountId = 'workspace-other'
      if (variant === 'wrong-platform') result.connection.groupType = 'gemini'
      if (variant === 'missing-connection') return json({ ...result, connection: undefined })
      if (variant === 'invalid-status') result.configurationStatus = 'not_applicable'
      if (variant === 'old-backend') return json({ connection: result.connection })
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-pending]').text()).toContain('勿再次导入')
    expect(dialog(wrapper).text()).toContain(harness.requests[0].operationId)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
  })

  it('preserves completed facts with unavailable configuration and keeps list-refresh failures separate', async () => {
    harness.importResponse = async (req: RealConnectRequest) => json({ ...success(req), configuration: { priority: 100 } })
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.connectionResponse = async () => json({ message: 'admin.mySites.errors.request' }, 500)
    await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('导入已完成，配置暂无法读取')
    expect(dialog(wrapper).get('[data-import-refresh-error]').text()).toContain('导入结果已返回，但列表刷新失败')
    expect(dialog(wrapper).text()).not.toContain('真实对接创建失败')
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    await dialog(wrapper).get('form').trigger('submit'); expect(harness.requests).toHaveLength(1)
  })

  it.each(['mapping', 'connections', 'rates'])('closes after a confirmed creation and reports %s refresh failure on the page without claiming import failure', async source => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    if (source === 'mapping') harness.mappingResponse = async () => json({ message: 'admin.mySites.errors.request' }, 500)
    if (source === 'connections') harness.connectionResponse = async () => json({ message: 'admin.mySites.errors.request' }, 500)
    if (source === 'rates') harness.listGroupRates.mockRejectedValueOnce(new Error('admin.groupRates.errors.request'))
    await submit(wrapper)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('导入结果已返回，但列表刷新失败；请刷新列表查看。不要因此再次导入。')
    expect(wrapper.text()).toContain('不要因此再次导入')
    expect(wrapper.text()).not.toContain('真实对接创建失败')
    expect(harness.requests).toHaveLength(1)
  })

  it('closes right after a confirmed creation while the list refreshes in the background', async () => {
    const pendingRows = deferred<ReturnType<typeof rows>>()
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.listGroupRates.mockImplementationOnce(() => pendingRows.promise)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    pendingRows.resolve(rows()); await flushPromises()
    expect(wrapper.text()).toContain('C5 上游组')
    expect(wrapper.text()).not.toContain('列表刷新失败')
    expect(wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.element).toHaveProperty('disabled', false)
    expect(harness.requests).toHaveLength(1)
  })

  it('keeps all close and submit controls frozen while independent refreshes are still loading for a result that stays open', async () => {
    const pendingRows = deferred<ReturnType<typeof rows>>()
    harness.importResponse = async (req: RealConnectRequest) => json({ ...success(req), configuration: { priority: 100 } })
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.listGroupRates.mockImplementationOnce(() => pendingRows.promise)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    const done = dialog(wrapper).findAll('button').find(button => button.text() === '完成')!
    expect(done.element).toHaveProperty('disabled', true)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    await dialog(wrapper).get('form').trigger('submit'); expect(harness.requests).toHaveLength(1)
    pendingRows.resolve(rows()); await flushPromises()
    expect(done.element).toHaveProperty('disabled', false)
  })

  it('submits enabled passthrough and closes after the confirmed creation', async () => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('[aria-label="透传"]').trigger('click'); await submit(wrapper)
    expect(harness.requests[0].accountSettings?.passthrough).toBe(true)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('keeps NewAPI main-site requests on the original settings-free API branch', async () => {
    harness.platform = 'newapi'
    harness.currentAccount.value = { id: 'workspace-c5', platform: 'newapi' }
    harness.importResponse = async () => json({ connection: {} })
    const wrapper = await openView(); await chooseGroup(wrapper)
    expect(dialog(wrapper).find('#import-concurrency').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-priority-explain]').exists()).toBe(false)
    const channelSelect = dialog(wrapper).findAll('select').find(select => select.text().includes('请选择渠道类型'))!
    await channelSelect.setValue('1'); await submit(wrapper)
    expect(harness.requests).toHaveLength(1)
    expect(harness.requests[0]).not.toHaveProperty('accountSettings')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each(['missing-switch', 'invalid-model-state', 'empty-live-models', 'duplicate-groups', 'wildcard-live-model', 'wrong-account'])('preserves completed binding but never claims confirmed invalid configuration: %s', async variant => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = success(req)
      if (variant === 'missing-switch') return json({ ...result, configuration: { ...result.configuration, poolMode: undefined } })
      if (variant === 'invalid-model-state') result.configuration.modelState = 'current_whitelist'
      if (variant === 'empty-live-models') result.configuration.models = []
      if (variant === 'duplicate-groups') result.configuration.ownGroups.push(result.configuration.ownGroups[0])
      if (variant === 'wildcard-live-model') result.configuration.models = ['model-*']
      if (variant === 'wrong-account') result.configuration.adminAccountId = '102'
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('配置暂无法读取')
    expect(dialog(wrapper).get('[data-import-success]').text()).not.toContain('主站配置已确认')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
  })

  it.each(['unknown-message', 'unknown-stage', 'missing-retry', 'wrong-id-type', 'resource-not-needed', 'confirmed-retry-409'])('does not trust malformed failure contracts: %s', async variant => {
    const response = failure()
    if (variant === 'unknown-message') response.message = 'untrusted raw upstream text'
    if (variant === 'unknown-stage') response.stage = 'unknown'
    if (variant === 'missing-retry') delete (response as Partial<typeof response>).retryAllowed
    if (variant === 'wrong-id-type') (response as any).upstreamKeyId = 207
    if (variant === 'resource-not-needed') response.cleanup = 'not_needed'
    harness.importResponse = async () => json(response, variant === 'confirmed-retry-409' ? 409 : 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(true)
    expect(dialog(wrapper).find('[data-import-failure]').exists()).toBe(false)
    expect(dialog(wrapper).text()).not.toContain('untrusted raw upstream text')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })

  it.each(['current_whitelist', 'current_unrestricted', 'not_required'])('shows replay current configuration %s without claiming fresh model sync', async state => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = success(req)
      result.configuration = { ...result.configuration, observation: 'current', priority: 0, concurrency: 2000, ownGroups: [{ id: '12', name: '现有分组' }], modelState: state, passthrough: state === 'not_required', models: state === 'current_whitelist' ? ['alias-*'] : [] }
      result.connection.upstreamGroupName = '主站返回的新分组名称'
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('主站当前配置')
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('现有分组（12）')
    expect(dialog(wrapper).text()).not.toContain('已由主站同步并保存')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
  })

  it.each(['success', 'failure'])('ignores %s arriving after workspace switch and does not refresh the new workspace', async outcome => {
    const pending = deferred<Response>(); harness.importResponse = () => pending.promise
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    harness.currentAccount.value = { id: 'workspace-new', displayName: '新工作区', platform: 'sub2api' }
    await flushPromises()
    const calls = harness.listGroupRates.mock.calls.length
    pending.resolve(outcome === 'success' ? json(success(harness.requests[0])) : json(failure(), 502)); await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('主站读回名称')
    expect(wrapper.text()).not.toContain('主站同步上游可用模型失败')
    expect(harness.listGroupRates).toHaveBeenCalledTimes(calls)
  })

  it('ignores a completed response after page unmount', async () => {
    const pending = deferred<Response>(); harness.importResponse = () => pending.promise
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    const calls = harness.listGroupRates.mock.calls.length
    wrapper.unmount(); wrappers.splice(wrappers.indexOf(wrapper), 1)
    pending.resolve(json(success(harness.requests[0]))); await flushPromises()
    expect(harness.listGroupRates).toHaveBeenCalledTimes(calls)
  })

  it.each(['workspace', 'same-id-platform'])('keeps an in-flight post-success refresh from replacing rows after %s changes', async change => {
    const pendingRows = deferred<ReturnType<typeof rows>>()
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.listGroupRates.mockImplementationOnce(() => pendingRows.promise)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    harness.currentAccount.value = change === 'workspace'
      ? { id: 'workspace-new', displayName: '新工作区', platform: 'sub2api' }
      : { id: 'workspace-c5', displayName: 'C5 隔离工作区', platform: 'newapi' }
    pendingRows.resolve({ ...rows(), items: [{ ...rate, groupName: '不得出现的迟到旧工作区分组' }] }); await flushPromises()
    expect(wrapper.text()).not.toContain('不得出现的迟到旧工作区分组')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('reports initial group loading failures without enabling import', async () => {
    harness.mappingResponse = async () => json({ message: 'admin.mySites.errors.request' }, 500)
    const wrapper = await openView()
    expect(dialog(wrapper).text()).toContain('主站分组加载失败')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    expect(harness.requests).toHaveLength(0)
  })

  it('preserves non-sensitive connection response fields while discarding credentials and unrelated data', async () => {
    const request: RealConnectRequest = { upstreamSiteId: 'site-c5', upstreamGroupId: '21', upstreamGroupName: '  C5 上游组  ', groupType: 'openai', ownGroupIds: ['10'], accountSettings: { priorityMode: 'automatic', priority: 100, concurrency: 50, passthrough: false, poolMode: true, upstreamBillingProbeEnabled: true } }
    harness.importResponse = async (req: RealConnectRequest) => { const result = success(req); result.connection.upstreamGroupName = req.upstreamGroupName.trim(); return json({ ...result, privateMarker: 'discarded', connection: { ...result.connection, upstreamKey: 'discarded', credentials: { privateMarker: 'discarded' } } }) }
    const result = await realConnect(request, 'workspace-c5')
    expect(result.connection).toMatchObject({ ownGroupNames: ['主站确认甲', '主站确认乙'], provisioningMode: 'managed', canDeleteRemote: true, pricingMappingEnabled: true })
    expect(result.connection).not.toHaveProperty('upstreamKey')
    expect(result.connection).not.toHaveProperty('credentials')
    expect(result).not.toHaveProperty('privateMarker')
    expect(result.configurationStatus).toBe('confirmed')
  })
})


describe('approved import selection regression', () => {
  it('RED keeps the platform selector available for classified sources', async () => {
    const wrapper = await openView()
    const select = dialog(wrapper).find('select')
    expect(select.exists()).toBe(true)
    expect(select.element).toHaveProperty('value', 'openai')
    expect(select.findAll('option').filter(o => o.attributes('value'))).toHaveLength(9)
    await chooseGroup(wrapper)
    await select.setValue('gemini')
    expect(dialog(wrapper).text()).not.toContain('表单分组甲')
    await chooseGroup(wrapper, 'Gemini 分组')
    await submit(wrapper)
    expect(harness.requests[0]).toMatchObject({ groupType: 'gemini', ownGroupIds: ['12'], accountSettings: { passthrough: false } })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })
  it('RED dashboard failure cannot remove the Sub2API safety contract', async () => {
    harness.dashboardFailure = true
    harness.importResponse = async () => json(failure({ cleanup: 'retained', retryAllowed: false }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(harness.requests[0]).toHaveProperty('accountSettings')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(true)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
  })
  it.each([null, { id: 'workspace-c5', platform: '' }, { id: 'workspace-c5', platform: 'grok' }])('RED unknown main information forbids all creation: %j', async account => {
    harness.currentAccount.value = account
    if (account === null) {
      const wrapper = mount(GroupRatesView, { attachTo: document.body }); wrappers.push(wrapper)
      await flushPromises()
      expect(harness.requests).toHaveLength(0)
      expect(harness.bindings).toHaveLength(0)
      expect(wrapper.findAll('button').some(button => button.text().trim() === '配置对接')).toBe(false)
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(harness.listGroupRates).not.toHaveBeenCalled()
      expect(wrapper.text()).toContain('工作区')
      return
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(harness.requests).toHaveLength(0)
    expect(dialog(wrapper).text()).toContain('当前主站信息未就绪')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })
  it('RED busy received by binding locks saving and mode changes', async () => {
    harness.bindingResponse = async () => json(failure({message:'admin.mySites.errors.importInProgress',stage:'validation',cleanup:'pending',retryAllowed:false,upstreamKeyId:undefined}),409)
    const wrapper = await openView()
    await chooseReuse(wrapper)
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
    await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('所选分组、Key、主站账号或本次操作编号正在处理')
    expect(dialog(wrapper).text()).not.toContain('这个上游分组正在导入或绑定')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    const automatic = dialog(wrapper).findAll('button').find(b => b.text().trim()==='新建账号')!
    expect(automatic.element).toHaveProperty('disabled', true)
    await automatic.trigger('click'); await submit(wrapper)
    expect(harness.bindings).toHaveLength(1); expect(harness.requests).toHaveLength(0)
  })
})


describe('binding response isolation and failure display', () => {
  const setupBinding = async (wrapper: VueWrapper) => {
    await chooseReuse(wrapper)
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
  }
  it.each(['busy','success'])('ignores stale binding %s after workspace changes', async result => {
    const response=deferred<Response>(); harness.bindingResponse=()=>response.promise
    const wrapper=await openView(); await setupBinding(wrapper); await submit(wrapper)
    expect(harness.bindings).toHaveLength(1)
    harness.currentAccount.value={id:'other-workspace',platform:'sub2api'}; await flushPromises()
    await wrapper.findAll('button').find(b=>b.text().trim()==='配置对接')!.trigger('click'); await flushPromises()
    response.resolve(result==='busy'?json({message:'admin.mySites.errors.importInProgress'},409):json({connection:{}})); await flushPromises()
    expect(dialog(wrapper).text()).not.toContain('这个上游分组正在导入或绑定')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).get('#import-priority').element).toHaveProperty('disabled',false)
  })
  it('invalidates the dialog when the same workspace changes platform', async () => {
    const wrapper=await openView()
    harness.currentAccount.value={id:'workspace-c5',platform:'newapi'}; await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.requests).toHaveLength(0)
  })
  it('ignores stale Key loading after returning to automatic creation', async () => {
    const response=deferred<Response>(); harness.keyResponse=()=>response.promise
    const wrapper=await openView()
    await chooseReuse(wrapper)
    await dialog(wrapper).findAll('button').find(b=>b.text().trim()==='新建账号')!.trigger('click'); await dialog(wrapper).findAll('button').find(b=>b.text().trim()==='新建 Key')!.trigger('click'); await flushPromises()
    response.resolve(json([{id:'old-key',name:'过期Key',status:'active'}])); await flushPromises()
    expect(dialog(wrapper).text()).not.toContain('过期Key')
    expect(dialog(wrapper).get('[data-import-platform-select]').element).toHaveProperty('value','openai')
  })
  it('shows connectionExists distinctly and keeps other binding failures readable', async () => {
    harness.bindingResponse=async()=>json(failure({message:'admin.mySites.errors.connectionExists',stage:'validation',cleanup:'not_needed',retryAllowed:true,upstreamKeyId:undefined}),400)
    const wrapper=await openView(); await setupBinding(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('已经存在')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled',false)
  })
  it.each(['importInProgress','importSourceGroupUnavailable','importGroupsLoadFailed','request'])('shows the new trusted failure %s in Chinese with safe retry semantics', async message => {
    const blocked=['importInProgress','importSourceGroupUnavailable'].includes(message)
    harness.importResponse=async()=>json(failure({message:'admin.mySites.errors.'+message,stage:message==='importSourceGroupUnavailable'?'persistence':'validation',cleanup:blocked?'retained':'not_needed',retryAllowed:!blocked,upstreamKeyId:blocked?'207':undefined}),blocked?409:502)
    const wrapper=await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).not.toContain('admin.mySites.errors.'+message)
    expect(submitButton(wrapper).element).toHaveProperty('disabled',blocked)
  })
})


it('falls back to readable failure text when a trusted translation is unavailable', async () => {
  const original = localeFns.te
  vi.spyOn(localeFns,'te').mockImplementation(key => key==='admin.mySites.errors.importGroupsLoadFailed'?false:original(key))
  harness.importResponse=async()=>json({message:'admin.mySites.errors.importGroupsLoadFailed',stage:'validation',cleanup:'not_needed',retryAllowed:true},502)
  const wrapper=await openView();await chooseGroup(wrapper);await submit(wrapper)
  expect(dialog(wrapper).text()).toContain('真实对接创建失败')
  expect(dialog(wrapper).text()).not.toContain('admin.mySites.errors.importGroupsLoadFailed')
  expect(submitButton(wrapper).element).toHaveProperty('disabled',false)
})


describe('import diagnostics preserve existing safety decisions', () => {
  it.each(['not-array', 'too-many', 'bad-stage', 'bad-target', 'array-target', 'bad-message', 'bad-reason', 'bad-status', 'bad-detail'])('drops illegal diagnostic %s while retaining trusted retry result', async mode => {
    let diagnostics: any = [{ stage: 'upstream_key', target: 'upstream', message: 'admin.mySites.errors.importUpstreamKeyFailed', detail: '上游明确拒绝创建' }]
    if (mode === 'not-array') diagnostics = 'unsafe-raw-details'
    if (mode === 'too-many') diagnostics = Array(4).fill(diagnostics[0])
    if (mode === 'bad-stage') diagnostics[0].stage = 'injected'
    if (mode === 'bad-target') diagnostics[0].target = 'injected'
    if (mode === 'array-target') diagnostics[0].target = ['upstream']
    if (mode === 'bad-message') diagnostics[0].message = 'injected.raw.secret'
    if (mode === 'bad-reason') diagnostics[0].reason = 'injected.raw.secret'
    if (mode === 'bad-status') diagnostics[0].httpStatus = 403.5
    if (mode === 'bad-detail') diagnostics[0].detail = 'unsafe-raw-details\u0000'
    harness.importResponse = async () => json(failure({ message: 'admin.mySites.errors.importUpstreamKeyFailed', stage: 'upstream_key', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, upstreamResourceName: undefined, diagnostics }), 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('详细原因无法读取')
    expect(dialog(wrapper).text()).toContain('本次未留下待处理资源')
    expect(dialog(wrapper).text()).not.toContain('unsafe-raw-details')
    expect(dialog(wrapper).text()).not.toContain('injected.raw.secret')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', false)
  })

  it('keeps trusted 401 preflight failure and original auth expiry handling', async () => {
    const { handleAuthExpired } = await import('@/modules/auth/api/auth')
    vi.mocked(handleAuthExpired).mockClear()
    harness.importResponse = async () => json({ message: 'auth.errors.unauthorized', stage: 'validation', cleanup: 'not_needed', retryAllowed: true, diagnostics: [{ stage: 'validation', target: 'local', message: 'auth.errors.unauthorized', detail: '登录已失效，本次未创建账号或 Key' }] }, 401)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(handleAuthExpired).toHaveBeenCalledTimes(1)
    expect(dialog(wrapper).text()).toContain('本次未创建账号或 Key')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', false)
  })

  it('rejects a raw 401 as unknown outcome while still expiring auth', async () => {
    harness.importResponse = async () => json({ message: 'auth.errors.unauthorized' }, 401)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(true)
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    expect(dialog(wrapper).text()).not.toContain('本次未创建账号或 Key')
  })

  it.each(['upstreamInsufficientBalance', 'upstreamKeyQuotaExhausted', 'upstreamKeyExpired', 'announcementAckRequired'])('shows a concrete next action for structured reason %s', async reason => {
    harness.importResponse = async () => json(failure({ diagnostics: [{ stage: 'upstream_key', target: 'upstream', message: 'admin.mySites.errors.importUpstreamKeyFailed', reason: 'admin.upstream.errors.' + reason, httpStatus: 200, detail: '上游给出了明确拒绝原因' }] }), 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('对端 HTTP 状态：200')
    expect(text).toContain('下一步')
    expect(text).toContain('上游')
    expect(text).not.toContain('admin.upstream.errors.' + reason)
  })
})

it('clears a completed warning when reopening and ignores an old warning after workspace switch', async () => {
  harness.importResponse = async (req: RealConnectRequest) => json(warningSuccess(req))
  const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
  expect(dialog(wrapper).text()).toContain('导入成功，模型未同步')
  await dialog(wrapper).findAll('button').find(button => button.text().trim() === '完成')!.trigger('click')
  await wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.trigger('click')
  await flushPromises()
  expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
  expect(dialog(wrapper).find('[data-import-diagnostics]').exists()).toBe(false)
  const pending = deferred<Response>()
  harness.importResponse = async () => pending.promise
  await chooseGroup(wrapper)
  await dialog(wrapper).get('form').trigger('submit')
  await flushPromises()
  const oldRequest = harness.requests[harness.requests.length - 1]!
  harness.currentAccount.value = { id: 'new-workspace', platform: 'sub2api' }
  await flushPromises()
  pending.resolve(json(warningSuccess(oldRequest)))
  await flushPromises()
  expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  expect(wrapper.find('[data-import-diagnostics]').exists()).toBe(false)
})

describe('R1 concentrated import display regressions', () => {
  it.each(['main', 'upstream'] as const)('keeps the actual %s request target and safe proxy detail without shared reason guesses', async target => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = warningSuccess(req)
      if (target === 'main') result.diagnostics[0] = { ...modelWarningDiagnostic, reason: 'admin.upstream.errors.upstreamServerError', httpStatus: 502, detail: '主站返回：上游返回 HTTP 403，请查看该步骤记录' }
      else return json(failure({ message: 'admin.mySites.errors.importUpstreamKeyFailed', stage: 'upstream_key', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ stage: 'upstream_key', target, message: 'admin.mySites.errors.importUpstreamKeyFailed', reason: 'admin.upstream.errors.forbidden', httpStatus: 403, detail: '上游不允许创建 Key' }] }), 502)
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).not.toMatch(/防护拦截|限制了来源 IP|上游服务异常|连接上游超时/)
    if (target === 'main') {
      expect(text).toContain('主站返回了服务错误')
      expect(text).toContain('对端 HTTP 状态：502')
      expect(text).toContain('上游返回 HTTP 403')
    } else {
      expect(text).toContain('上游站点拒绝了请求')
      expect(text).toContain('上游不允许创建 Key')
    }
  })

  it('does not let a secondary model warning become the title of a blocking model-stage failure', async () => {
    harness.importResponse = async () => json(failure({ diagnostics: [
      { stage: 'model_sync', target: 'main', message: 'admin.mySites.errors.importModelSyncFailed', detail: 'invalid\u0000initial' },
      { ...modelWarningDiagnostic },
    ] }), 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[role="alert"]').text()).toContain('未创建主站账号')
    expect(dialog(wrapper).text()).toContain(modelWarningDiagnostic.detail)
    expect(dialog(wrapper).text()).toContain('详细原因无法读取')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', false)
  })

  it('keeps passthrough clean-success automatic close and the explicit import refresh warning', async () => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    await dialog(wrapper).get('[aria-label="透传"]').trigger('click')
    harness.connectionResponse = async () => { throw new Error('synthetic refresh failure') }
    await submit(wrapper)
    expect(harness.requests[0]?.accountSettings?.passthrough).toBe(true)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('导入结果已返回，但列表刷新失败')
    expect(wrapper.text()).toContain('不要因此再次导入')
    expect(harness.requests).toHaveLength(1)
  })

  it('does not publish an old clean-success refresh warning after a workspace change', async () => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    const pendingRefresh = deferred<Response>()
    harness.connectionResponse = async () => pendingRefresh.promise
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    harness.currentAccount.value = { id: 'new-workspace', platform: 'sub2api' }
    await flushPromises()
    pendingRefresh.resolve(json({ message: 'admin.mySites.errors.request' }, 500))
    await flushPromises()
    expect(wrapper.text()).not.toContain('导入结果已返回，但列表刷新失败')
    expect(harness.requests).toHaveLength(1)
  })
})

it('keeps a missing import-only reason translation readable without using the shared speculative wording', async () => {
  const original = localeFns.te
  vi.spyOn(localeFns, 'te').mockImplementation(key => key === 'admin.groupRates.connect.importResult.reasons.forbidden' ? false : original(key))
  harness.importResponse = async (req: RealConnectRequest) => json(warningSuccess(req))
  const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
  expect(dialog(wrapper).text()).toContain('未取得可安全显示的具体原因')
  expect(dialog(wrapper).text()).toContain(modelWarningDiagnostic.detail)
  expect(dialog(wrapper).text()).not.toContain('admin.groupRates.connect.importResult.reasons.forbidden')
  expect(dialog(wrapper).text()).not.toMatch(/防护拦截|限制了来源 IP/)
})

// Primary-agent key regression contract for the model-warning change.
// Implementers must preserve these business expectations.
const modelWarningDiagnostic = {
  stage: 'model_sync', target: 'main', message: 'admin.mySites.errors.importModelSyncWarning',
  reason: 'admin.upstream.errors.forbidden', httpStatus: 403,
  detail: '主站返回：请求被拒绝，请检查接口权限',
}
const warningSuccess = (req: RealConnectRequest) => {
  const result: any = success(req)
  result.configuration.modelState = 'not_synced'
  result.configuration.models = []
  result.diagnostics = [{ ...modelWarningDiagnostic }]
  return result
}

describe('model warning primary-agent RED business contract', () => {
  it('R1 RED keeps an old failure reason neutral when optional diagnostics are absent', async () => {
    harness.importResponse = async () => json(failure({ reason: 'admin.upstream.errors.forbidden' }), 502)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).not.toMatch(/防护拦截|限制了来源 IP/)
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
    expect(dialog(wrapper).text()).toContain('未创建主站账号')
    expect(dialog(wrapper).text()).toContain('可重新导入')
  })
  it.each([
    ['admin.upstream.errors.forbidden', 403],
    ['admin.upstream.errors.upstreamServerError', 502],
    ['admin.upstream.errors.networkTimeout', undefined],
  ])('R1 RED shows a neutral main-site cause without inferring protection or upstream failure: %s', async (reason, httpStatus) => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = warningSuccess(req)
      result.diagnostics[0] = { ...modelWarningDiagnostic, reason, httpStatus, detail: '主站模型同步没有返回可用结果' }
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('主站')
    expect(text).not.toMatch(/防护拦截|限制了来源 IP|上游服务异常|连接上游超时/)
    expect(text).not.toContain('余额不足，请充值')
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    expect(harness.requests).toHaveLength(1)
  })

  it('R1 RED preserves the initial failure title when its optional diagnostic is invalid', async () => {
    harness.importResponse = async () => json(failure({
      message: 'admin.mySites.errors.importConfigurationMismatch', stage: 'configuration_check', cleanup: 'retained', retryAllowed: false,
      adminResourceId: '101', diagnostics: [
        { stage: 'configuration_check', target: 'main', message: 'admin.mySites.errors.importConfigurationMismatch', detail: 'invalid\u0000initial' },
        { ...modelWarningDiagnostic },
        { stage: 'account_cleanup', target: 'main', message: 'admin.mySites.errors.compensationPendingVerification', detail: '主站不允许删除当前账号' },
      ],
    }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const primary = dialog(wrapper).get('[role="alert"]').text()
    expect(primary).toContain('主站保存的账号配置与请求不一致')
    expect(primary).not.toContain('模型同步失败')
    expect(dialog(wrapper).text()).toContain(modelWarningDiagnostic.detail)
    expect(dialog(wrapper).text()).toContain('后续清理失败')
    expect(dialog(wrapper).text()).toContain('详细原因无法读取')
    expect(dialog(wrapper).text()).not.toContain('invalid')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })

  it('R1 RED closes clean success but says not to import again when list refresh fails', async () => {
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.connectionResponse = async () => { throw new Error('synthetic refresh failure') }
    await submit(wrapper)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('导入结果已返回，但列表刷新失败')
    expect(wrapper.text()).toContain('不要因此再次导入')
    expect(harness.requests).toHaveLength(1)
  })

  it('shows warning success with confirmed config, locks creation and completion only closes', async () => {
    harness.importResponse = async (req: RealConnectRequest) => json(warningSuccess(req))
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('导入成功，模型未同步')
    expect(text).toContain('主站账号和本地关联已保存')
    expect(text).toContain('尚未建立模型白名单')
    expect(text).toContain('导入成功不代表模型可用')
    expect(text).toContain('请到主站账号设置重新同步并保存模型白名单，无需再次导入')
    expect(text).toContain(modelWarningDiagnostic.detail)
    expect(text).toContain('仅凭 403 无法确认是否余额不足')
    expect(text).toContain('完成只关闭当前结果，不会再次创建账号或修改主站')
    expect(text).not.toContain('未创建主站账号')
    expect(text).not.toContain('模型已同步')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
    await dialog(wrapper).findAll('button').find(button => button.text().trim() === '完成')!.trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.requests).toHaveLength(1)
  })

  it('keeps a trusted preflight 409 failed, says no resources created and forbids another submit', async () => {
    harness.importResponse = async () => json(failure({
      message: 'admin.adminAccounts.errors.noCurrentAccount', stage: 'validation', cleanup: 'not_needed', retryAllowed: false,
      upstreamKeyId: undefined, upstreamResourceName: undefined,
      diagnostics: [{ stage: 'validation', target: 'local', message: 'admin.adminAccounts.errors.noCurrentAccount', detail: '没有选择当前工作区，请先选择工作区' }],
    }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('本次未创建账号或 Key')
    expect(dialog(wrapper).text()).toContain('重新打开导入窗口')
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-success]').exists()).toBe(false)
    expect(dialog(wrapper).text()).not.toContain('账号可能')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })

  it('displays original failure, model warning and cleanup issue together without retry', async () => {
    harness.importResponse = async () => json(failure({
      message: 'admin.mySites.errors.compensationPendingVerification', stage: 'configuration_check', cleanup: 'retained', retryAllowed: false,
      adminResourceId: '101', diagnostics: [
        { stage: 'configuration_check', target: 'main', message: 'admin.mySites.errors.importConfigurationMismatch', detail: 'Priority 要求 100，实际 999' },
        { ...modelWarningDiagnostic },
        { stage: 'account_cleanup', target: 'main', message: 'admin.mySites.errors.compensationPendingVerification', reason: 'admin.upstream.errors.forbidden', httpStatus: 403, detail: '主站不允许删除当前账号' },
      ],
    }), 409)
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('Priority 要求 100，实际 999')
    expect(text).toContain(modelWarningDiagnostic.detail)
    expect(text).toContain('主站不允许删除当前账号')
    expect(text).toContain('后续清理失败')
    expect(text).toContain('101'); expect(text).toContain('207')
    expect(text).not.toContain('导入成功')
    expect(text).not.toContain('可重新导入')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
  })

  it.each(['missing-warning', 'wrong-target', 'nonempty-models', 'passthrough', 'control-detail', 'oversize-detail'])('keeps confirmed association without accepting invalid warning configuration: %s', async mode => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = warningSuccess(req)
      if (mode === 'missing-warning') delete result.diagnostics
      if (mode === 'wrong-target') result.diagnostics[0].target = 'upstream'
      if (mode === 'nonempty-models') result.configuration.models = ['invented']
      if (mode === 'passthrough') result.configuration.passthrough = true
      if (mode === 'control-detail') result.diagnostics[0].detail = 'unsafe\u0000text'
      if (mode === 'oversize-detail') result.diagnostics[0].detail = 'x'.repeat(513)
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('配置暂无法读取')
    expect(dialog(wrapper).text()).not.toContain('导入成功，模型未同步')
    expect(dialog(wrapper).text()).not.toContain('模型已同步')
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })

  it('preserves warning success when refreshing lists fails and renders details as plain text', async () => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = warningSuccess(req)
      result.diagnostics[0].detail = '<img src=x onerror=alert(1)> 主站提示'
      return json(result)
    }
    const wrapper = await openView(); await chooseGroup(wrapper)
    harness.connectionResponse = async () => { throw new Error('synthetic refresh failure') }
    await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('导入成功，模型未同步')
    expect(dialog(wrapper).text()).toContain('列表刷新失败')
    expect(dialog(wrapper).text()).toContain('不要因此再次导入')
    expect(dialog(wrapper).text()).toContain('<img src=x onerror=alert(1)> 主站提示')
    expect(dialog(wrapper).find('img').exists()).toBe(false)
    await dialog(wrapper).get('form').trigger('submit'); await flushPromises()
    expect(harness.requests).toHaveLength(1)
  })
})


describe('Grok complete import result and existing binding interaction', () => {
  const hint = '选择 Grok 后会创建 Grok 平台的主站账号；请在下面选择 Grok 分组或组合分组，再点击“创建并对接”。这里不设置探活或答题。'
  it('sends manual Priority, both Grok groups and all explicit false switches', async () => {
    const wrapper = await openView('grok')
    await dialog(wrapper).findAll('button').find(button => button.text() === '人工')!.trigger('click')
    await dialog(wrapper).get('#import-priority').setValue('7')
    await dialog(wrapper).get('#import-concurrency').setValue('73')
    await dialog(wrapper).get('[role="switch"][aria-label="Pool Mode"]').trigger('click')
    await dialog(wrapper).get('[role="switch"][aria-label="自动探测上游声明倍率"]').trigger('click')
    await chooseGroup(wrapper, 'Grok 分组甲'); await chooseGroup(wrapper, 'Grok 分组乙'); await submit(wrapper)
    expect(harness.requests[0]).toMatchObject({ groupType: 'grok', ownGroupIds: ['20', '21'], accountSettings: { priorityMode: 'manual', priority: 7, concurrency: 73, passthrough: false, poolMode: false, upstreamBillingProbeEnabled: false } })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })
  it('shows the complete Grok warning and only allows completion to close it', async () => {
    harness.importResponse = async (req: RealConnectRequest) => json(warningSuccess(req))
    const wrapper = await openView('grok'); await chooseGroup(wrapper, 'Grok 分组甲'); await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('导入成功，模型未同步。')
    expect(text).toContain('主站账号和本地关联已保存。读取上游模型列表失败，尚未建立模型白名单；导入成功不代表模型可用。模型同步失败不会自动停用主站账号。')
    expect(text).toContain('请到主站账号设置重新同步并保存模型白名单，无需再次导入。')
    expect(text).toContain(modelWarningDiagnostic.detail)
    expect(text).toContain('Grok')
    expect(text).not.toContain('模型已同步')
    expect(text).not.toContain('已由主站同步')
    expect(text).not.toMatch(/租约|回执|收口|对账|权威|矩阵|source=|schedulable=/)
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-pending]').exists()).toBe(false)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
    await dialog(wrapper).findAll('button').find(button => button.text().trim() === '完成')!.trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.requests).toHaveLength(1)
  })
  it.each(['current_whitelist', 'current_unrestricted', 'unavailable'])('shows Grok replay %s without calling it fresh model synchronization', async state => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result: any = success(req)
      if (state === 'unavailable') { result.configurationStatus = 'unavailable'; delete result.configuration }
      else result.configuration = { ...result.configuration, observation: 'current', priority: 0, concurrency: 2000, modelState: state, models: state === 'current_whitelist' ? ['existing-alias-*'] : [], ownGroups: [{ id: '20', name: '当前 Grok 分组' }] }
      return json(result)
    }
    const wrapper = await openView('grok'); await chooseGroup(wrapper, 'Grok 分组甲'); await submit(wrapper)
    const summary = dialog(wrapper).get('[data-import-success]').text()
    expect(summary).toContain(state === 'unavailable' ? '配置暂无法读取' : '当前')
    expect(summary).not.toContain('已由主站同步')
    expect(summary).not.toContain('导入成功，模型未同步')
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
  })
  it.each(['retained', 'pending'])('retains Grok IDs and prevents another create after cleanup=%s', async cleanup => {
    harness.importResponse = async () => json(failure({ message: 'admin.mySites.errors.accountCreationPendingVerification', stage: 'account_create', cleanup, retryAllowed: false, adminResourceId: '101' }), 409)
    const wrapper = await openView('grok'); await chooseGroup(wrapper, 'Grok 分组甲'); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('101'); expect(dialog(wrapper).text()).toContain('207')
    expect(dialog(wrapper).text()).not.toContain('导入成功')
    expect(submitButton(wrapper).element).toHaveProperty('disabled', true)
    await submit(wrapper); expect(harness.requests).toHaveLength(1)
  })
  it('binds an existing Grok resource without account creation controls or the Grok creation hint', async () => {
    harness.resourceResponse = async () => json([{ id: '101', name: '既有 Grok 账号', platform: 'grok', type: 'apikey', status: 'active', groupIds: ['20', '21'] }])
    const wrapper = await openView('grok')
    expect(dialog(wrapper).text()).toContain(hint)
    await chooseReuse(wrapper)
    expect(dialog(wrapper).text()).not.toContain(hint)
    expect(dialog(wrapper).text()).toContain('保留原账号配置；如需换上游，将只修改上游地址与 Key。')
    expect(dialog(wrapper).find('[data-import-platform-select]').exists()).toBe(false)
    expect(dialog(wrapper).find('#import-concurrency').exists()).toBe(false)
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('20'); await flushPromises()
    expect(dialog(wrapper).text()).toContain('既有 Grok 账号')
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true); await submit(wrapper)
    expect(harness.bindings).toHaveLength(1)
    expect(harness.bindings[0]).toMatchObject({ adminGroupId: '20', adminResourceId: '101', upstreamKeyId: '207' })
    expect(harness.bindings[0]).not.toHaveProperty('accountSettings')
    expect(harness.requests).toHaveLength(0)
    expect(dialog(wrapper).get('[data-import-success]').text()).toContain('主站已有分组')
  })
})

describe('connect dialog shows each main-site group multiplier with its estimated profit margin', () => {
  const profitGroups = [
    { id: '10', groupName: '利润分组甲', platform: 'openai', multiplier: 1.5 },
    { id: '11', groupName: '利润分组乙', platform: 'openai', multiplier: 1 },
    { id: '12', groupName: '利润分组平', platform: 'openai', multiplier: 1.2 },
    { id: '13', groupName: '利润分组零', platform: 'openai', multiplier: 0 },
    { id: '14', groupName: '利润分组负', platform: 'openai', multiplier: -1 },
  ]
  const importHelp = '每个分组右侧的利润率，是假设账号放进该分组时的估算：（该分组倍率－上方“上游倍率”）÷该分组倍率，只用于参考，不会修改主站；显示“—”时，下方写明原因。'
  const bindHelp = '下拉选项里的利润率，是假设账号放进该分组时的估算：（该分组倍率－上方“上游倍率”）÷该分组倍率，只用于参考，不会修改主站。显示“—”表示该分组倍率不大于零（主站没有返回倍率时也按 0 显示），或上方“上游倍率”缺失；前者请到主站检查分组倍率，后者请到上游管理同步后点‘刷新数据’。'
  const zeroReason = '这个分组的倍率不大于零（主站没有返回倍率时也按 0 显示），无法估算利润率，请到主站检查该分组倍率'
  const costReason = '上方“上游倍率”缺失，无法估算利润率，请到上游管理同步后点‘刷新数据’'
  const openWithCost = async (cost: number | null) => {
    harness.mappingResponse = async () => json({ ownGroups: profitGroups, mappings: [] })
    harness.listGroupRates.mockImplementation(async () => ({ ...rows(), items: [{ ...rate, currentMultiplier: cost }] }))
    const wrapper = mount(GroupRatesView, { attachTo: document.body })
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text().trim() === '配置对接')!.trigger('click')
    await flushPromises()
    return wrapper
  }
  const profitCell = (wrapper: VueWrapper, name: string) => dialog(wrapper).findAll('label').find(label => label.text().includes(name))!.get('[data-connect-group-profit]')
  const marginLine = (wrapper: VueWrapper, name: string) => profitCell(wrapper, name).findAll('span').find(span => span.text().startsWith('利润率'))!
  const chooseBind = async (wrapper: VueWrapper) => { await chooseReuse(wrapper) }
  const bindOptions = (wrapper: VueWrapper) => dialog(wrapper).get('#existing-admin-group').findAll('option').filter(option => option.attributes('value'))

  it('automatic creation rows show multiplier, margin with the list color rule, and a reason for a zero multiplier', async () => {
    const wrapper = await openWithCost(1.2)
    expect(dialog(wrapper).get('[data-connect-profit-help]').text()).toBe(importHelp)
    expect(dialog(wrapper).find('[data-bind-profit-help]').exists()).toBe(false)
    expect(profitCell(wrapper, '利润分组甲').text()).toContain('1.5x')
    expect(marginLine(wrapper, '利润分组甲').text()).toBe('利润率 20.00%')
    expect(marginLine(wrapper, '利润分组甲').classes()).toContain('text-emerald-600')
    expect(marginLine(wrapper, '利润分组乙').text()).toBe('利润率 -20.00%')
    expect(marginLine(wrapper, '利润分组乙').classes()).toContain('text-destructive')
    expect(marginLine(wrapper, '利润分组平').text()).toBe('利润率 0.00%')
    expect(marginLine(wrapper, '利润分组平').classes()).toContain('text-warning')
    expect(marginLine(wrapper, '利润分组零').text()).toBe('利润率 —')
    expect(profitCell(wrapper, '利润分组零').text()).toContain(zeroReason)
    expect(profitCell(wrapper, '利润分组负').text()).toContain('-1x')
    expect(marginLine(wrapper, '利润分组负').text()).toBe('利润率 —')
    expect(profitCell(wrapper, '利润分组负').text()).toContain(zeroReason)
    expect(profitCell(wrapper, '利润分组甲').text()).not.toContain(zeroReason)
    expect(profitCell(wrapper, '利润分组甲').text()).not.toContain(costReason)
    await chooseGroup(wrapper, '利润分组甲'); await submit(wrapper)
    expect(harness.requests).toHaveLength(1)
    expect(harness.requests[0]!.ownGroupIds).toEqual(['10'])
  })

  it('automatic creation rows explain a missing upstream multiplier instead of guessing a margin', async () => {
    const wrapper = await openWithCost(null)
    for (const name of ['利润分组甲', '利润分组乙', '利润分组平']) {
      expect(marginLine(wrapper, name).text()).toBe('利润率 —')
      expect(profitCell(wrapper, name).text()).toContain(costReason)
    }
    expect(profitCell(wrapper, '利润分组零').text()).toContain(zeroReason)
    expect(profitCell(wrapper, '利润分组负').text()).toContain(zeroReason)
    expect(profitCell(wrapper, '利润分组负').text()).not.toContain(costReason)
    expect(dialog(wrapper).text()).not.toContain('%')
  })

  it('binding options append the same margin to each group and keep the group id values', async () => {
    const wrapper = await openWithCost(1.2)
    await chooseBind(wrapper)
    expect(dialog(wrapper).find('[data-connect-profit-help]').exists()).toBe(false)
    expect(dialog(wrapper).get('[data-bind-profit-help]').text()).toBe(bindHelp)
    expect(bindOptions(wrapper).map(option => option.text())).toEqual(['利润分组甲 · 1.5x · 利润率 20.00%', '利润分组乙 · 1x · 利润率 -20.00%', '利润分组平 · 1.2x · 利润率 0.00%', '利润分组零 · 0x · 利润率 —', '利润分组负 · -1x · 利润率 —'])
    expect(bindOptions(wrapper).map(option => option.attributes('value'))).toEqual(['10', '11', '12', '13', '14'])
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true); await submit(wrapper)
    expect(harness.bindings).toHaveLength(1)
    expect(harness.bindings[0]).toMatchObject({ adminGroupId: '10', adminResourceId: '101', upstreamKeyId: '207' })
  })

  it('binding options show a dash for every group when the upstream multiplier is missing', async () => {
    const wrapper = await openWithCost(null)
    await chooseBind(wrapper)
    expect(bindOptions(wrapper).map(option => option.text())).toEqual(['利润分组甲 · 1.5x · 利润率 —', '利润分组乙 · 1x · 利润率 —', '利润分组平 · 1.2x · 利润率 —', '利润分组零 · 0x · 利润率 —', '利润分组负 · -1x · 利润率 —'])
    expect(dialog(wrapper).get('[data-bind-profit-help]').text()).toBe(bindHelp)
  })
})

describe('accurate import result account names', () => {
  it('shows the saved account name when successful configuration cannot be read', async () => {
    harness.importResponse=async(req:RealConnectRequest)=>{const payload:any=success(req);payload.configurationStatus='unavailable';delete payload.configuration;return json(payload)}
    const w=await openView();await chooseGroup(w);await submit(w)
    expect(dialog(w).get('[data-import-success]').text()).toContain('本地记录名称')
    expect(dialog(w).get('[data-import-success]').text()).toContain('主站账号编号 101')
    expect(dialog(w).find('[data-import-pending]').exists()).toBe(false)
    expect(dialog(w).find('button[type="submit"]').exists()).toBe(false)
  })
  it.each(['pending','retained'])('labels missing account names and auxiliary IDs without borrowing the upstream name: %s',async cleanup=>{
    harness.importResponse=async()=>json(failure({message:'admin.mySites.errors.accountCreationPendingVerification',stage:'account_create',cleanup,retryAllowed:false,adminResourceId:'213',upstreamResourceName:'这是上游资源名称不能冒充主站名'}),409)
    const w=await openView();await chooseGroup(w);await submit(w)
    expect(dialog(w).text()).toContain('本次资源：账号（名称暂未读到）（主站账号编号 213），上游 Key 编号 207。')
    expect(dialog(w).text()).not.toContain('待核对资源：主站账号')
    expect(dialog(w).text()).not.toContain('账号「这是上游资源名称不能冒充主站名」')
    expect(submitButton(w).element).toHaveProperty('disabled',true)
    await submit(w);expect(harness.requests).toHaveLength(1)
  })
})

describe('New API group registration warning is independent of model and configuration results', () => {
  const groupWarning = { stage: 'newapi_group_registration', target: 'main', message: 'admin.mySites.errors.newAPIGroupRegistrationUnconfirmed', detail: '主站详情没有返回已登记的分组名称' }
  it.each([false, true])('keeps confirmed configuration and both warnings when needed (model warning: %s)', async (modelWarning) => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = modelWarning ? warningSuccess(req) : success(req)
      return json({ ...result, diagnostics: [...('diagnostics' in result ? result.diagnostics as any[] : []), groupWarning] })
    }
    const wrapper = await openView('openai', 'newapi')
    await chooseGroup(wrapper)
    await submit(wrapper)
    const text = dialog(wrapper).text()
    expect(text).toContain('账号和 Key 已对接，但主站没有确认上游分组登记')
    expect(text).toContain('主站详情没有返回已登记的分组名称')
    expect(text).toContain('不要重复创建账号')
    expect(text).not.toContain('配置暂无法读取')
    expect(text.includes('导入成功，模型未同步')).toBe(modelWarning)
    expect(dialog(wrapper).find('[data-import-diagnostics-unavailable]').exists()).toBe(false)
    expect(dialog(wrapper).find('button[type="submit"]').exists()).toBe(false)
    const count = harness.requests.length
    await dialog(wrapper).findAll('button').find(button => button.text() === '完成')!.trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(harness.requests.length).toBe(count)
  })
  it.each([[{...groupWarning, target:'upstream'}], [{...groupWarning, message: 'wrong'}], [{...groupWarning, detail: 'unsafe\u0000text'}], [[groupWarning, groupWarning]]])('malformed group diagnostics do not invalidate a valid existing model warning: %j', async bad => {
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = warningSuccess(req)
      return json({ ...result, diagnostics: [...result.diagnostics, ...(Array.isArray(bad) ? bad : [bad])] })
    }
    const wrapper = await openView(); await chooseGroup(wrapper); await submit(wrapper)
    expect(dialog(wrapper).text()).toContain('导入成功，模型未同步')
    expect(dialog(wrapper).text()).not.toContain('配置暂无法读取')
    expect(dialog(wrapper).text()).not.toContain('账号和 Key 已对接，但主站没有确认上游分组登记')
    expect(dialog(wrapper).find('[data-import-diagnostics-unavailable]').exists()).toBe(true)
  })
})

it.each(['newapi','sub2api'])('only explains new group registration for applicable upstream type: %s',async platform=>{
  const wrapper=await openView('openai',platform)
  expect(dialog(wrapper).text().includes('新建主站账号时会同时登记这个上游 Key 的分组')).toBe(platform==='newapi')
  expect(dialog(wrapper).text()).not.toContain('开启定时登记后，已有账号的上游分组')
  await chooseReuse(wrapper)
  expect(dialog(wrapper).text().includes('开启定时登记后，已有账号的上游分组将在下一次任务中核对')).toBe(platform==='newapi')
  expect(dialog(wrapper).text()).not.toContain('新建主站账号时会同时登记')
  expect(harness.requests).toHaveLength(0)
  expect(harness.bindings).toHaveLength(0)
})

describe('ordinary import chooses Key and main account independently', () => {
  const chooseKey = async (wrapper: VueWrapper) => {
    await dialog(wrapper).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click')
    await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
  }
  const chooseAccount = async (wrapper: VueWrapper) => {
    await dialog(wrapper).findAll('button').find(b => b.text().trim() === '使用已有账号')!.trigger('click')
    await dialog(wrapper).get('#existing-admin-group').setValue('10')
    await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
  }
  const acknowledgment = (wrapper: VueWrapper) => dialog(wrapper).findAll('label')
    .find(l => l.text().includes('确认必要时更换'))!.get('input[type="checkbox"]')

  it('reuses a Key without losing new-account form settings or sending a complete Key value', async () => {
    harness.keyResponse = async () => json([{ id:'207', name:'既有 Key', key:'fixture-not-a-credential', keyPreview:'fixture-private-preview', status:'active', groupId:'21', groupName:'C5 上游组' }])
    harness.importResponse = async (req:RealConnectRequest)=>{const result=success(req);return json({...result,connection:{...result.connection,provisioningMode:'managed_account',canDeleteRemote:false}})}
    const w = await openView()
    await dialog(w).get('#import-concurrency').setValue('72')
    await chooseGroup(w)
    await chooseKey(w)
    expect(dialog(w).text()).toContain('Key 编号 207')
    expect(dialog(w).text()).not.toContain('fixture-not-a-credential')
    expect(dialog(w).text()).not.toContain('fixture-private-preview')
    expect(dialog(w).get('#import-concurrency').element).toHaveProperty('value','72')
    await submit(w)
    expect(harness.requests).toHaveLength(1)
    expect(harness.requests[0]).toMatchObject({upstreamKeyId:'207', ownGroupIds:['10'], accountSettings:{concurrency:72}})
    expect(harness.requests[0]).not.toHaveProperty('upstreamKey')
    expect(harness.requests[0]).not.toHaveProperty('adminResourceId')
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })

  it('uses an existing Key to create a Gemini account in the composite group', async () => {
    harness.mappingResponse = async () => json({ ownGroups: [{ id: '30', groupName: '画图分组', platform: 'composite', multiplier: 1 }], mappings: [] })
    harness.importResponse = async (req: RealConnectRequest) => {
      const result = success(req)
      return json({ ...result, connection: { ...result.connection, provisioningMode: 'managed_account', canDeleteRemote: false } })
    }
    const w = await openView('gemini')
    await chooseGroup(w, '画图分组')
    await chooseKey(w)
    await submit(w)
    expect(harness.requests).toHaveLength(1)
    expect(harness.requests[0]).toMatchObject({ groupType: 'gemini', upstreamKeyId: '207', ownGroupIds: ['30'] })
    expect(harness.bindings).toHaveLength(0)
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })

  it('creates a new Key to reuse an existing account only after explicit acknowledgment', async () => {
    const w = await openView()
    await chooseAccount(w)
    expect(dialog(w).find('#import-concurrency').exists()).toBe(false)
    expect(dialog(w).text()).toContain('现有分组：表单分组甲')
    expect(dialog(w).text()).toContain('只修改所选主站账号的上游地址和 Key')
    expect(submitButton(w).element).toHaveProperty('disabled',true)
    await submit(w)
    expect(harness.bindings).toHaveLength(0)
    await acknowledgment(w).setValue(true)
    await submit(w)
    expect(harness.bindings).toEqual([expect.objectContaining({adminGroupId:'10',adminResourceId:'101',groupType:'openai',ownGroupIds:[],replaceAdminCredential:true})])
    expect(harness.bindings[0]).not.toHaveProperty('accountSettings')
    expect(harness.bindings[0]).not.toHaveProperty('upstreamKeyId')
    expect(dialog(w).get('[data-import-success]').text()).toContain('主站已有分组')
  })

  it('both existing resources can bind without edits, and an explicit mismatch failure can be retried with acknowledgment', async () => {
    harness.bindingResponse = async ()=>json(failure({message:'admin.mySites.errors.importSettingsInvalid',stage:'validation',cleanup:'not_needed',retryAllowed:true,upstreamKeyId:undefined}),400)
    const w=await openView()
    await chooseKey(w)
    await chooseAccount(w)
    expect(acknowledgment(w).element).toHaveProperty('checked',false)
    await submit(w)
    expect(harness.bindings[0]).toMatchObject({upstreamKeyId:'207',adminGroupId:'10',adminResourceId:'101',groupType:'openai',ownGroupIds:[]})
    expect(harness.bindings[0].replaceAdminCredential).not.toBe(true)
    expect(harness.bindings[0]).not.toHaveProperty('accountSettings')
    expect(dialog(w).find('[data-import-pending]').exists()).toBe(false)
    expect(submitButton(w).element).toHaveProperty('disabled',false)
    await acknowledgment(w).setValue(true)
    await submit(w)
    expect(harness.bindings[1]).toMatchObject({replaceAdminCredential:true})
  })

  it.each([false, true])('selects a concrete account in a mixed composite group (existing key=%s)', async (reuseKey) => {
    harness.mappingResponse = async () => json({ ownGroups: [...groups, { id: '30', groupName: '画图分组', platform: 'composite', multiplier: 1 }], mappings: [] })
    harness.resourceResponse = async () => json([
      {id:'101', name:'Gemini 原生图片账号', platform:'gemini', type:'apikey', status:'active',groupIds:['30']},
      {id:'102', name:'OpenAI 图片账号', platform:'openai', type:'apikey', status:'active',groupIds:['30']},
      {id:'103', name:'不在组内', platform:'gemini', type:'apikey',status:'active',groupIds:['12']},
      {id:'104', name:'非 API Key 账号', platform:'gemini', type:'oauth',status:'active',groupIds:['30']},
      {id:'105', name:'无效组合账号', platform:'composite', type:'apikey',status:'active',groupIds:['30']},
    ])
    const w = await openView('gemini')
    if (reuseKey) await chooseKey(w)
    await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有账号')!.trigger('click')
    await dialog(w).get('#existing-admin-group').setValue('30')
    await flushPromises()
    expect(dialog(w).text()).toContain('Gemini 原生图片账号')
    expect(dialog(w).text()).toContain('OpenAI 图片账号')
    expect(dialog(w).text()).not.toContain('不在组内')
    expect(dialog(w).text()).not.toContain('非 API Key 账号')
    expect(dialog(w).text()).not.toContain('无效组合账号')
    await dialog(w).get('input[type="radio"][value="101"]').setValue(true)
    if (!reuseKey) await acknowledgment(w).setValue(true)
    await submit(w)
    expect(harness.bindings).toHaveLength(1)
    expect(harness.bindings[0]).toMatchObject({ adminGroupId:'30', adminResourceId:'101', groupType:'gemini', ownGroupIds:[] })
    expect(harness.requests).toHaveLength(0)
    expect(dialog(w).get('[data-import-success]').text()).toContain('主站已有分组')
  })

  it('filters non-API-Key or other-platform accounts and clears acknowledgment when the selected account changes', async () => {
    harness.resourceResponse=async()=>json([
      {id:'101', name:'可复用账号甲', platform:'openai', type:'apikey', status:'active',groupIds:['10']},
      {id:'102', name:'可复用账号乙', platform:'openai', type:'apikey', status:'active',groupIds:['10']},
      {id:'103', name:'不同平台账号', platform:'gemini', type:'apikey',status:'active',groupIds:['10']},
      {id:'104', name:'非 API Key 账号', platform:'openai', type:'oauth',status:'active',groupIds:['10']},
    ])
    const w=await openView()
    await chooseAccount(w)
    expect(dialog(w).text()).not.toContain('不同平台账号')
    expect(dialog(w).text()).not.toContain('非 API Key 账号')
    await acknowledgment(w).setValue(true)
    await dialog(w).get('input[type="radio"][value="102"]').setValue(true)
    expect(acknowledgment(w).element).toHaveProperty('checked',false)
    expect(submitButton(w).element).toHaveProperty('disabled',true)
  })

  it('shows the masked comparison and result in the alert and clears it when the selection changes', async () => {
    const message = 'admin.mySites.errors.importCredentialMismatch'
    const detail = 'API 地址一致。主站账号 #101 的 Key（有 sk- 前缀）sk-abc...1234。所选上游 Key #207（无 sk- 前缀）xyzabc...5678。Key 内容不同。主站账号和上游 Key 均未修改。请核对账号正在使用的 Key 后重新选择。'
    harness.bindingResponse = async () => json(failure({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ message, stage: 'validation', target: 'local', detail }] }), 400)
    const wrapper = await openView()
    await chooseKey(wrapper)
    await chooseAccount(wrapper)
    await submit(wrapper)

    const alert = dialog(wrapper).get('[role="alert"]').text()
    expect(alert).toContain('对接未保存。请核对下面两项。')
    expect(alert).toContain(detail)
    expect(dialog(wrapper).text()).not.toContain('请检查平台和分组后重试')
    expect(dialog(wrapper).find('[data-import-failure]').exists()).toBe(false)
    expect(dialog(wrapper).find('[data-import-diagnostics]').exists()).toBe(false)
    expect(acknowledgment(wrapper).element).toHaveProperty('checked', false)

    await dialog(wrapper).findAll('button').find(button => button.text().trim() === '新建 Key')!.trigger('click')
    expect(dialog(wrapper).text()).not.toContain('sk-abc...1234')
    expect(dialog(wrapper).text()).not.toContain('对接未保存。请核对下面两项。')
  })

  it('rejects a reused-resource response for the wrong account even when other configuration is valid', async () => {
    harness.bindingResponse=async(req:RealConnectRequest)=>{const result=success(req);return json({...result,connection:{...result.connection,adminAccountId:'999',provisioningMode:'existing'}})}
    const w=await openView()
    await chooseKey(w); await chooseAccount(w); await submit(w)
    expect(dialog(w).find('[data-import-pending]').exists()).toBe(true)
    expect(dialog(w).find('[data-import-success]').exists()).toBe(false)
    expect(submitButton(w).element).toHaveProperty('disabled',true)
  })
})

describe('accurate import permission and resource explanations', () => {
  const selectBoth = async (wrapper: VueWrapper) => {
    await chooseReuse(wrapper)
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
  }
  it.each([true, false])('distinguishes explicit token permission evidence from a bare 403 (%s)', async explicit => {
    const message = 'admin.mySites.errors.importUpstreamKeyFailed'
    harness.bindingResponse = async () => json(failure({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ stage: 'validation', target: 'upstream', message, httpStatus: 403, reason: 'admin.upstream.errors.forbidden', detail: explicit ? '读取上游 Key 完整内容时失败。The access token lacks the required permission: [凭据已遮盖]' : '读取上游 Key 完整内容时失败。' }] }), 400)
    const w = await openView(); await selectBoth(w); await submit(w)
    const text = dialog(w).text()
    expect(text).toContain(explicit ? '上游访问令牌权限不足' : '核对已有上游 Key 失败')
    expect(text).toContain('读取上游 Key 完整内容时失败')
    if (explicit) expect(text).toContain('允许本次失败步骤所需的 Key 管理操作')
    else expect(text).not.toContain('上游访问令牌权限不足')
    expect(text).not.toContain('导入参数无效')
    expect(text).not.toContain('主站账号已创建')
    expect(submitButton(w).element).toHaveProperty('disabled', false)
  })
  it('does not describe unknown creation as a confirmed failure or cleanup attempt', async () => {
    harness.importResponse = async () => json(failure({ message: 'admin.mySites.errors.accountCreationPendingVerification', stage: 'account_create', cleanup: 'pending', retryAllowed: false, diagnostics: [{ stage: 'account_create', target: 'main', message: 'admin.mySites.errors.importAccountCreateFailed', detail: '响应中断' }] }), 409)
    const w = await openView(); await chooseGroup(w); await submit(w)
    const text = dialog(w).text()
    expect(text).toContain('账号创建结果尚未确认')
    expect(text).toContain('本次资源处理结果尚未确认')
    expect(text).not.toContain('主站账号创建失败')
    expect(text).not.toContain('资源清理结果尚未确认')
    expect(submitButton(w).element).toHaveProperty('disabled', true)
  })
  it('does not mistake an unavailable Key list for an empty Key list, and clears a failed list when a fresh read succeeds', async () => {
    const message = 'admin.mySites.errors.importUpstreamKeyFailed'
    harness.keyResponse = async () => json(failure({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ stage: 'validation', target: 'upstream', message, reason: 'admin.upstream.errors.forbidden', httpStatus: 403, detail: '读取上游 Key 列表时失败。拒绝读取列表' }] }), 500)
    const w = await openView()
    await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click'); await flushPromises()
    expect(dialog(w).text()).toContain('拒绝读取列表')
    expect(dialog(w).text()).not.toContain('当前上游分组没有可用凭据')
    harness.keyResponse = async () => json([])
    await dialog(w).findAll('button').find(b => b.text().trim() === '新建 Key')!.trigger('click')
    await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click'); await flushPromises()
    expect(dialog(w).text()).toContain('当前上游分组没有可用凭据')
    expect(dialog(w).text()).not.toContain('拒绝读取列表')
    expect(harness.requests).toHaveLength(0)
  })
  it('maintains prior retry protection while replacing outdated failure explanations after a selection change', async () => {
    const message = 'admin.mySites.errors.importUpstreamKeyFailed'
    harness.bindingResponse = async () => json(failure({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ stage: 'validation', target: 'upstream', message, detail: '上一次 Key 查询错误' }] }), 400)
    const w = await openView(); await selectBoth(w); await submit(w)
    expect(dialog(w).text()).toContain('上一次 Key 查询错误')
    const first = harness.bindings[0].operationId
    await dialog(w).findAll('button').find(b => b.text().trim() === '新建 Key')!.trigger('click'); await flushPromises()
    expect(dialog(w).text()).not.toContain('上一次 Key 查询错误')
    await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click'); await flushPromises()
    await dialog(w).get('input[type="radio"][value="207"]').setValue(true)
    await submit(w)
    expect(harness.bindings[1].operationId).not.toBe(first)
  })
})

describe('import read and resource result display matrix', () => {
  const selectBoth = async (wrapper: VueWrapper) => {
    await chooseReuse(wrapper)
    await dialog(wrapper).get('input[type="radio"][value="207"]').setValue(true)
    await dialog(wrapper).get('#existing-admin-group').setValue('10'); await flushPromises()
    await dialog(wrapper).get('input[type="radio"][value="101"]').setValue(true)
  }
  it.each(['newapi', 'sub2api'])('explains actual %s creation permissions before submission', async platform => {
    const w = await openView('openai', platform)
    const text = dialog(w).text()
    expect(text).toContain(platform === 'newapi' ? '需要创建、查找新 Key 和读取完整 Key 的权限' : '创建时由上游返回完整 Key，需要创建权限')
    expect(text).toContain('导入失败时可能需要清理本次新建的 Key')
    if (platform === 'sub2api') expect(text).not.toContain('需要创建、查找新 Key 和读取完整 Key 的权限')
    await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click'); await flushPromises()
    expect(dialog(w).text()).toContain('提交时需要读取完整 Key')
    expect(harness.requests).toHaveLength(0)
  })
  it('distinguishes independent malformed Key and denied account lists from successful empty results', async () => {
    const message = 'admin.mySites.errors.importConfigurationUnavailable'
    harness.keyResponse = async () => json({ items: [] })
    harness.resourceResponse = async () => json(failure({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, upstreamKeyId: undefined, diagnostics: [{ stage: 'validation', target: 'main', message, httpStatus: 403, reason: 'admin.upstream.errors.forbidden', detail: '主站禁止读取账号列表' }] }), 500)
    const w = await openView(); await chooseReuse(w)
    await dialog(w).get('#existing-admin-group').setValue('10'); await flushPromises()
    let text = dialog(w).text()
    expect(text).toContain('读取结果格式未确认')
    expect(text).toContain('主站禁止读取账号列表')
    expect(text).not.toContain('当前上游分组没有可用凭据')
    expect(text).not.toContain('该分组下没有符合平台的 API Key 类型账号')
    harness.resourceResponse = async () => json([])
    await dialog(w).get('#existing-admin-group').setValue('11'); await flushPromises()
    text = dialog(w).text()
    expect(text).toContain('该分组下没有符合平台的 API Key 类型账号')
    expect(text).not.toContain('主站禁止读取账号列表')
    expect(text).toContain('读取结果格式未确认')
    expect(submitButton(w).element).toHaveProperty('disabled', true)
    expect(harness.requests).toHaveLength(0)
    expect(harness.bindings).toHaveLength(0)
  })
  it('does not claim an existing account was created when configuration is unconfirmed', async () => {
    const message = 'admin.mySites.errors.importConfigurationUnavailable'
    harness.bindingResponse = async () => json(failure({ message, stage: 'configuration_check', cleanup: 'retained', retryAllowed: false, adminResourceId: '101', diagnostics: [{ stage: 'configuration_check', target: 'main', message, detail: '主站账号的实际配置无法重新确认。本次未修改已有资源，关联未保存' }] }), 409)
    const w = await openView(); await selectBoth(w); await submit(w)
    const text = dialog(w).text()
    expect(text).toContain('主站账号配置未能确认')
    expect(text).toContain('本次未修改已有资源')
    expect(text).not.toContain('主站账号已创建')
    expect(text).not.toContain('清理未完成')
    expect(submitButton(w).element).toHaveProperty('disabled', true)
  })
  it.each([true, false])('reports confirmed account deletion only if the outer error establishes it (%s)', async deleted => {
    const cleanupMessage = 'admin.mySites.errors.upstreamKeyCleanupPendingVerification'
    const initialMessage = deleted ? 'admin.mySites.errors.importConfigurationMismatch' : 'admin.mySites.errors.importUpstreamKeyFailed'
    const stage = deleted ? 'configuration_check' : 'upstream_key'
    harness.importResponse = async () => json(failure({ message: deleted ? cleanupMessage : initialMessage, stage, cleanup: 'pending', retryAllowed: false, adminResourceId: deleted ? '101' : undefined, diagnostics: [{ stage, target: deleted ? 'main' : 'upstream', message: initialMessage, detail: '本次原失败原因' }, { stage: 'key_cleanup', target: 'upstream', message: cleanupMessage, detail: 'Key 删除没有确认' }] }), 409)
    const w = await openView(); await chooseGroup(w); await submit(w)
    const text = dialog(w).text()
    expect(text).toContain('本次原失败原因')
    expect(text).toContain('Key 删除没有确认')
    expect(text).toContain('后续清理失败')
    if (deleted) expect(text).toContain('主站账号已删除')
    else expect(text).not.toContain('主站账号已删除')
    expect(submitButton(w).element).toHaveProperty('disabled', true)
  })
  it('keeps the non-retryable preflight result and blocks another submission after an editable selection changes', async () => {
    const message = 'admin.adminAccounts.errors.noCurrentAccount'
    harness.importResponse = async () => json({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: false, diagnostics: [{ stage: 'validation', target: 'local', message, detail: '工作区未确认' }] }, 409)
    const w = await openView(); await chooseGroup(w); await submit(w)
    await chooseGroup(w, '表单分组乙')
    expect(dialog(w).text()).toContain('工作区未确认')
    expect(submitButton(w).element).toHaveProperty('disabled', true)
    await submit(w)
    expect(harness.requests).toHaveLength(1)
  })
})

it('reports an explicit access-token permission denial for an existing Gemini account in a composite group', async () => {
  harness.mappingResponse = async () => json({ ownGroups: [...groups, { id: '99', groupName: '组合分组', platform: 'composite', multiplier: 1 }], mappings: [] })
  harness.resourceResponse = async () => json([{ id: '101', name: '已有 Gemini 账号', platform: 'gemini', type: 'apikey', status: 'active', groupIds: ['99'] }])
  const message = 'admin.mySites.errors.importUpstreamKeyFailed'
  harness.bindingResponse = async () => json({ message, stage: 'validation', cleanup: 'not_needed', retryAllowed: true, diagnostics: [{ stage: 'validation', target: 'upstream', message, reason: 'admin.upstream.errors.forbidden', httpStatus: 403, detail: '读取上游 Key 完整内容时失败。The access token lacks the required permission' }] }, 400)
  const w = await openView('gemini', 'newapi'); await chooseReuse(w)
  await dialog(w).get('input[type="radio"][value="207"]').setValue(true)
  await dialog(w).get('#existing-admin-group').setValue('99'); await flushPromises()
  await dialog(w).get('input[type="radio"][value="101"]').setValue(true)
  await submit(w)
  expect(harness.bindings[0]).toMatchObject({ groupType: 'gemini', adminGroupId: '99', adminResourceId: '101', upstreamKeyId: '207' })
  expect(dialog(w).text()).toContain('上游访问令牌权限不足')
  expect(dialog(w).text()).not.toContain('导入参数无效')
  expect(submitButton(w).element).toHaveProperty('disabled', false)
})

it('keeps the actual failed main group directory explanation when switching resource modes', async () => {
  harness.mappingResponse = async () => json({ message: 'admin.mySites.errors.request', detail: '主站拒绝读取分组目录', next: '请核对管理员分组查询权限' }, 500)
  const w = await openView()
  expect(dialog(w).text()).toContain('主站拒绝读取分组目录')
  await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有账号')!.trigger('click')
  await dialog(w).findAll('button').find(b => b.text().trim() === '使用已有 Key')!.trigger('click'); await flushPromises()
  expect(dialog(w).text()).toContain('主站拒绝读取分组目录')
  expect(dialog(w).text()).toContain('请核对管理员分组查询权限')
  expect(dialog(w).text()).not.toContain('主站暂无同平台分组')
  expect(submitButton(w).element).toHaveProperty('disabled', true)
  await submit(w)
  expect(harness.requests).toHaveLength(0)
  expect(harness.bindings).toHaveLength(0)
})
