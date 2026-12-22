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
  expect(wrapper.text()).toContain('上游站点、分组、模型报价、Key 用量、消费与错误退款账单、性能、倍率及费用历史')
  expect(wrapper.text()).toContain('分组利润同时需要主站运营读取权限')
  expect(wrapper.text()).toContain('按条件分页、单笔和请求号查询')
  expect(wrapper.text()).toContain('Key 仅显示脱敏值')
  expect(wrapper.text()).toContain('/api/ai/upstream-query')
  expect(wrapper.text()).toContain('AI 上游数据读取已开放')
  expect(wrapper.get('[data-testid="ai-detection-switch"]').attributes('aria-checked')).toBe('false')
  wrapper.unmount()
})

it('Caddy 日志读取按实际来源单独授权并保留其他权限', async () => {
  const configured = {
    ...initial,
    upstreamReadEnabled: true,
    upstreamReadAvailable: true,
    mainReadEnabled: true,
    mainReadAvailable: true,
    caddyReadEnabled: false,
    caddyReadAvailable: true,
    caddySources: [{ id: 'edge', name: 'Fixture Caddy', hosts: ['api.example.test'], runtime: true, available: true }],
  }
  const enabled = { ...configured, caddyReadEnabled: true, allowedIp: '192.0.2.10' }
  request.mockReset().mockResolvedValueOnce(configured)
    .mockResolvedValueOnce(enabled)
    .mockRejectedValueOnce(new Error('权限保存失败，请重试'))
    .mockResolvedValueOnce({ ...enabled, caddyReadAvailable: false, caddySources: [] })
    .mockResolvedValueOnce({ ...enabled, caddyReadAvailable: false, caddySources: [], caddyReadEnabled: false })
  const wrapper = mount(AICallView)
  await flushPromises()
  expect(wrapper.text()).toContain('Fixture Caddy')
  expect(wrapper.text()).toContain('api.example.test')
  expect(wrapper.text()).toContain('/api/ai/caddy-query')
  const toggle = wrapper.get('[data-testid="ai-caddy-read-switch"]')
  await wrapper.get('input[aria-label="允许访问的 AI IP"]').setValue('192.0.2.10')
  await toggle.trigger('click')
  await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, caddyReadEnabled: true, allowedIp: '192.0.2.10', ipSource: 'direct' }) })
  expect(toggle.attributes('aria-checked')).toBe('true')
  expect(wrapper.get('[data-testid="ai-main-read-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.get('[data-testid="ai-upstream-read-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.get('[data-testid="ai-detection-switch"]').attributes('aria-checked')).toBe('false')
  await toggle.trigger('click')
  await flushPromises()
  expect(wrapper.get('[role="alert"]').text()).toContain('权限保存失败')
  expect(toggle.attributes('aria-checked')).toBe('true')
  await wrapper.get('[role="alert"] button').trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain('当前工作区没有可用的 Caddy 日志源')
  expect(toggle.attributes('disabled')).toBeUndefined()
  await toggle.trigger('click')
  await flushPromises()
  expect(toggle.attributes('aria-checked')).toBe('false')
  expect(toggle.attributes('disabled')).toBeUndefined()
  wrapper.unmount()
})

it('默认开启并显示默认日志路径，可保存日志配置而无需再点击开关', async () => {
  const configured = { ...initial, allowedIp: '192.0.2.10', caddyReadEnabled: true, caddyReadAvailable: false,
    caddyConfigEditable: true, caddyConfig: { accessFile: '/var/log/caddy/api-access.log', hosts: [], runtime: false } }
  const caddyConfig = { accessFile: '/var/log/caddy/custom.log', hosts: ['api.example.test', 'alias.example.test'], runtime: true }
  request.mockReset().mockResolvedValueOnce(configured).mockResolvedValueOnce({ ...configured, caddyReadAvailable: true, caddyConfig, caddySources: [{ id: 'local', name: '本机 Caddy', hosts: caddyConfig.hosts, runtime: true, available: true, accessAvailable: true, runtimeEntryAvailable: true }] })
  const wrapper = mount(AICallView)
  await flushPromises()
  expect(wrapper.get('[data-testid="ai-caddy-read-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.get('input[aria-label="Caddy 日志文件"]').element.value).toBe('/var/log/caddy/api-access.log')
  expect(wrapper.text()).toContain('AI Caddy 日志读取已开启，日志源暂不可用')
  await wrapper.get('input[aria-label="Caddy 日志文件"]').setValue(caddyConfig.accessFile)
  await wrapper.get('textarea[aria-label="Caddy 主站域名"]').setValue(caddyConfig.hosts.join('\n'))
  await wrapper.get('input[type="checkbox"]').setValue(true)
  await wrapper.findAll('button').find(b => b.text() === '保存日志配置')!.trigger('click')
  await flushPromises()
  expect(request).toHaveBeenCalledWith('/settings/ai-call', { method: 'PUT', body: JSON.stringify({ workspaceId: initial.workspaceId, caddyConfig }) })
  expect(wrapper.get('[data-testid="ai-caddy-read-switch"]').attributes('aria-checked')).toBe('true')
  expect(wrapper.text()).toContain('AI Caddy 日志读取已开放')
  wrapper.unmount()
})

it('运行日志工具存在而访问文件不可读时不声称日志已经可读', async () => {
  request.mockReset().mockResolvedValueOnce({ ...initial, allowedIp: '192.0.2.10', caddyReadEnabled: true, caddyReadAvailable: true,
    caddySources: [{ id: 'edge', name: '本机 Caddy', hosts: ['api.example.test'], runtime: true, available: true, accessAvailable: false, runtimeEntryAvailable: true }] })
  const wrapper = mount(AICallView)
  await flushPromises()
  expect(wrapper.text()).toContain('运行日志入口已配置，读取权限以查询结果为准')
  expect(wrapper.text()).toContain('AI Caddy 日志读取已开启，访问日志暂不可读，可尝试查询运行日志')
  expect(wrapper.text()).not.toContain('AI Caddy 日志读取已开放')
  wrapper.unmount()
})
