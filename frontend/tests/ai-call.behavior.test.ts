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
const initial = { workspaceId: 'fixture-workspace', userId: 'fixture-user', enabled: false, configured: false }

it('权限开关保存实际返回状态，配置缺失与错误均可见', async () => {
  request.mockReset().mockResolvedValueOnce(initial).mockResolvedValueOnce({ ...initial, enabled: true }).mockRejectedValueOnce(new Error('保存失败，请刷新确认'))
  const wrapper = mount(AICallView)
  await flushPromises()
  const toggle = wrapper.get('[role="switch"]')
  expect(toggle.attributes('aria-checked')).toBe('false')
  expect(wrapper.text()).toContain('独立 AI 调用凭证尚未配置')
  expect(wrapper.text()).toContain('按时间查询历史报告')
  await toggle.trigger('click'); await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, enabled: true }) })
  expect(toggle.attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).toContain('权限已保存')
  await toggle.trigger('click'); await flushPromises()
  expect(wrapper.get('[role="alert"]').text()).toContain('保存失败，请刷新确认')
  expect(toggle.attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).not.toContain('权限已保存')
  wrapper.unmount()
})
