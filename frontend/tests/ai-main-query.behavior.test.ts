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

it('主站运营独立授权，明细权限及 Hub Key 脱敏说明', async () => {
  const initial = { workspaceId: 'fixture-workspace', enabled: true, upstreamReadEnabled: true, upstreamReadAvailable: true, allowedIp: '192.0.2.10', ipSource: 'direct', directIp: '192.0.2.10', cloudflareIp: '', available: true, mainReadAvailable: true, mainReadEnabled: false, mainReadDetailsEnabled: false }
  const main = { ...initial, mainReadEnabled: true }
  const details = { ...main, mainReadDetailsEnabled: true }
  request.mockReset().mockResolvedValueOnce(initial).mockResolvedValueOnce(main).mockResolvedValueOnce(details).mockResolvedValueOnce(initial)
  const wrapper = mount(AICallView)
  await flushPromises()
  expect(wrapper.find('[data-testid="ai-main-details-switch"]').exists()).toBe(false)
  await wrapper.get('[data-testid="ai-main-read-switch"]').trigger('click'); await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, mainReadEnabled: true, allowedIp: initial.allowedIp, ipSource: 'direct' }) })
  expect(wrapper.get('[data-testid="ai-main-details-switch"]').attributes('aria-checked')).toBe('false')
  expect(wrapper.text()).toContain('未开启时其他运营统计照常查询')
  expect(wrapper.text()).toContain('Hub 仅提供脱敏后的 Key 显示值')
  await wrapper.get('[data-testid="ai-main-details-switch"]').trigger('click'); await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, mainReadDetailsEnabled: true, allowedIp: initial.allowedIp, ipSource: 'direct' }) })
  expect(wrapper.get('[data-testid="ai-main-details-switch"]').attributes('aria-checked')).toBe('true')
  await wrapper.get('[data-testid="ai-main-read-switch"]').trigger('click'); await flushPromises()
  expect(wrapper.find('[data-testid="ai-main-details-switch"]').exists()).toBe(false)
  expect(wrapper.get('[data-testid="ai-detection-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.get('[data-testid="ai-upstream-read-switch"]').attributes('aria-checked')).toBe('true')
  wrapper.unmount()
})
