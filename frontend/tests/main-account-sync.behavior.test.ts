// @vitest-environment jsdom
import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import MainAccountSyncSettings from '@/modules/admin/components/settings/MainAccountSyncSettings.vue'

const api = vi.hoisted(() => ({ readMainAccountSync: vi.fn(), saveMainAccountSync: vi.fn() }))
vi.mock('@/modules/admin/api/settings', () => api)
const scope = { workspaceAdminAccountId: 'ws', workspaceCreatedAt: '2026-12-01T00:00:00Z' }

it('loads the current scope, validates minutes and preserves recent results after disabling sync', async () => {
  api.readMainAccountSync.mockResolvedValueOnce({
    ...scope, enabled: true, intervalMinutes: 30,
    latest: { startedAt: scope.workspaceCreatedAt, lastSuccessAt: scope.workspaceCreatedAt, updated: 12, registered: 4, error: '账单读取不完整' },
  })
  const w = mount(MainAccountSyncSettings, { props: { scope } })
  await flushPromises()
  expect(w.text()).toContain('最近成功')
  expect(w.text()).toContain('账单读取不完整')
  expect(w.text()).toContain('更新 12 条')
  expect(w.text()).toContain('新登记 4 条')
  const minutes = w.get('[type=number]')
  for (const n of ['9', '361', '30.5', '']) {
    await minutes.setValue(n)
    expect(w.get('fieldset button').attributes('disabled')).toBeDefined()
  }
  await minutes.setValue('10')
  await w.get('[type=checkbox]').setValue(false)
  api.saveMainAccountSync.mockResolvedValueOnce({ ...scope, enabled: false, intervalMinutes: 10 })
  await w.get('fieldset button').trigger('click')
  await flushPromises()
  expect(api.saveMainAccountSync).toHaveBeenCalledWith(scope, false, 10, expect.any(AbortSignal))
  expect(w.text()).toContain('已关闭')
  expect(w.text()).toContain('更新 12 条')
  w.unmount()
})

it('distinguishes account data sync and verification and explains a first failure', async () => {
  api.readMainAccountSync.mockResolvedValueOnce({
    ...scope, enabled: true, intervalMinutes: 30,
    latest: { startedAt: scope.workspaceCreatedAt, verificationFailures: 2, error: '读取主站分组列表失败，HTTP 403，管理员权限不足，请核对权限' },
  })
  const w = mount(MainAccountSyncSettings, { props: { scope } })
  await flushPromises()
  expect(w.text()).toContain('主站资料同步')
  expect(w.text()).toContain('从未成功')
  expect(w.text()).toContain('请求号核对失败 2 个账号')
  expect(w.text()).toContain('读取主站分组列表失败，HTTP 403，管理员权限不足，请核对权限')
  w.unmount()
})

it('ignores responses after workspace switches, shows a failed save and permits reloading', async () => {
  let finish!: (value: unknown) => void
  const next = { ...scope, workspaceAdminAccountId: 'next' }
  const saved = { ...next, enabled: false, intervalMinutes: 360 }
  api.readMainAccountSync.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    .mockResolvedValue(saved)
  const w = mount(MainAccountSyncSettings, { props: { scope } })
  await w.setProps({ scope: next })
  finish({ ...scope, enabled: true, intervalMinutes: 30 })
  await flushPromises()
  expect((w.get('[type=number]').element as HTMLInputElement).value).toBe('360')
  await w.get('[type=checkbox]').setValue(true)
  api.saveMainAccountSync.mockRejectedValueOnce(new Error('保存失败'))
  await w.get('fieldset button').trigger('click')
  await flushPromises()
  expect(w.get('[role=alert]').text()).toContain('保存结果未确认')
  await w.get('button').trigger('click')
  await flushPromises()
  expect((w.get('[type=checkbox]').element as HTMLInputElement).checked).toBe(false)
  w.unmount()
})
