// @vitest-environment jsdom
import { mount, flushPromises } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import { ref } from 'vue'
import AICallView from '../src/modules/admin/views/AICallView.vue'

const request = vi.hoisted(() => vi.fn())
vi.mock('../src/modules/admin/api/adminRequest', () => ({ requestJson: request }))
vi.mock('../src/modules/admin/composables/useAdminAccounts', () => ({
  useAdminAccounts: () => ({ currentAccount: ref({ id: 'fixture-workspace', platform: 'sub2api' }), isSwitching: ref(false), isCurrentAccountSession: () => true }),
}))
const initial = { workspaceId: 'fixture-workspace', enabled: false, allowedIp: '', ipSource: 'direct', directIp: '192.0.2.10', cloudflareIp: '', available: true }

it('权限开关保存实际返回状态，配置缺失与错误均可见', async () => {
  request.mockReset().mockResolvedValueOnce(initial).mockResolvedValueOnce({ ...initial, enabled: true, allowedIp: '192.0.2.10', ipSource: 'direct' }).mockRejectedValueOnce(new Error('保存失败，请刷新确认'))
  const wrapper = mount(AICallView)
  await flushPromises()
  const toggle = wrapper.get('[role="switch"]')
  expect(toggle.attributes('aria-checked')).toBe('false')
  expect(wrapper.text()).toContain('尚未设置允许访问的 IP')
  expect(wrapper.text()).toContain('按时间查询历史报告')
  await wrapper.get('input[aria-label="允许访问的 AI IP"]').setValue('192.0.2.10')
  await toggle.trigger('click'); await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, enabled: true, allowedIp: '192.0.2.10', ipSource: 'direct' }) })
  expect(toggle.attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).toContain('权限已保存')
  await toggle.trigger('click'); await flushPromises()
  expect(wrapper.get('[role="alert"]').text()).toContain('保存失败，请刷新确认')
  expect(toggle.attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).not.toContain('权限已保存')
  wrapper.unmount()
})

it('连接方式选择 Cloudflare 时使用其来源 IP，保存时同时更新连接方式', async () => {
  request.mockReset().mockResolvedValueOnce({ ...initial, cloudflareIp: '192.0.2.20' }).mockResolvedValueOnce({ ...initial, ipSource: 'cloudflare', allowedIp: '192.0.2.20', cloudflareIp: '192.0.2.20' })
  const wrapper = mount(AICallView)
  await flushPromises()
  await wrapper.get('#ai-ip-source').setValue('cloudflare')
  expect(wrapper.text()).toContain('当前访问 IP 192.0.2.20')
  const button = (label: string) => wrapper.findAll('button').find(b => b.text() === label)!
  await button('使用当前 IP').trigger('click')
  await button('保存设置').trigger('click'); await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, enabled: false, allowedIp: '192.0.2.20', ipSource: 'cloudflare' }) })
  expect(wrapper.text()).not.toContain('授权用户 ID')
  wrapper.unmount()
})

it('上游读取许可单独开启，检测状态延续服务返回', async () => {
  request.mockReset().mockResolvedValueOnce({ ...initial, upstreamReadEnabled: false, upstreamReadAvailable: true })
    .mockResolvedValueOnce({ ...initial, upstreamReadEnabled: true, upstreamReadAvailable: true, allowedIp: '192.0.2.10' })
  const wrapper = mount(AICallView)
  await flushPromises()
  await wrapper.get('input[aria-label="允许访问的 AI IP"]').setValue('192.0.2.10')
  await wrapper.get('[data-testid="ai-upstream-read-switch"]').trigger('click')
  await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, upstreamReadEnabled: true, allowedIp: '192.0.2.10', ipSource: 'direct' }) })
  expect(wrapper.get('[data-testid="ai-upstream-read-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).toContain('指定站点的站方性能统计，以及指定分组的模型价格')
  expect(wrapper.text()).toContain('我方账户用量汇总和已记录的分组倍率变化')
  expect(wrapper.text()).toContain('逐笔账单和错误记录需要上游提供安全接口')
  expect(wrapper.text()).toContain('/api/ai/upstream-billing')
  expect(wrapper.text()).toContain('AI 上游数据读取已开放')
  expect(wrapper.get('[data-testid="ai-detection-switch"]').attributes('aria-checked')).toBe('false')
  wrapper.unmount()
})
