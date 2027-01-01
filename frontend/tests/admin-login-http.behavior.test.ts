// @vitest-environment jsdom

import { mount } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import AdminLoginModal from '@/modules/admin/components/dashboard/AdminLoginModal.vue'
import { useDashboardAdmin } from '@/modules/admin/composables/useDashboardAdmin'
import type { DashboardAdminLoginForm } from '@/modules/admin/types/dashboardAdmin'

vi.mock('@/modules/auth/api/auth', () => ({
  getAccessToken: () => null,
  isUnauthorizedApiResponse: () => false,
  handleAuthExpired: vi.fn(),
  authUnauthorizedErrorKey: 'auth.errors.unauthorized',
}))

afterEach(() => vi.unstubAllGlobals())

const form: DashboardAdminLoginForm = {
  platform: 'sub2api', siteUrl: 'http://127.0.0.1:8080', authMethod: 'admin_key', adminKey: 'synthetic-key',
}

it('已有工作区遇到 404 后保留地址，重新校验和登录都显示站点原因，成功后清除提示', async () => {
  const message = 'admin.dashboard.adminAuth.errors.endpointNotFound'
  const status = { authenticated: false, baseUrl: form.siteUrl, authMethod: form.authMethod }
  const fetchMock = vi.fn()
    .mockResolvedValueOnce(Response.json({ ...status, errorKey: message }))
    .mockResolvedValueOnce(Response.json({ message }, { status: 502 }))
    .mockResolvedValueOnce(Response.json({ message }, { status: 502 }))
    .mockResolvedValueOnce(Response.json({ ...status, authenticated: true }))
  vi.stubGlobal('fetch', fetchMock)
  const admin = useDashboardAdmin()
  await admin.checkStatus()
  expect(admin.errorKey.value).toBe(message)
  expect(admin.status.value.baseUrl).toBe(form.siteUrl)
  expect(await admin.updateAdminCredentials()).toBe(false)
  expect(admin.errorKey.value).toBe(message)
  expect(await admin.submitLogin(form)).toBe(false)
  expect(admin.isModalOpen.value).toBe(true)
  expect(admin.status.value.authenticated).toBe(false)
  expect(admin.errorKey.value).toBe(message)
  const modal = mount(AdminLoginModal, {
    props: { open: false, submitting: false, errorKey: admin.errorKey.value, initialValue: {
      siteUrl: form.siteUrl, authMethod: form.authMethod,
    } },
    global: { stubs: { teleport: true } },
  })
  try {
    await modal.setProps({ open: true })
    const alert = modal.get('[role="alert"]').text()
    expect(alert).toContain('404')
    expect(alert).toContain('站点地址')
    expect(alert).not.toMatch(/鉴权失败|确认凭证|synthetic-key/)
    expect(modal.get<HTMLInputElement>('input[name="siteUrl"]').element.value).toBe(form.siteUrl)
    await modal.get('input[name="adminKey"]').setValue(form.adminKey)
    await modal.get('form').trigger('submit')
    expect(modal.emitted('submit')?.[0]?.[0]).toMatchObject(form)
  } finally {
    modal.unmount()
  }
  expect(await admin.submitLogin(form)).toBe(true)
  expect(admin.errorKey.value).toBeNull()
  expect(admin.isModalOpen.value).toBe(false)
  expect(admin.status.value.authenticated).toBe(true)
  expect(fetchMock).toHaveBeenCalledTimes(4)
})

it.each([
  ['accessDenied', '403'],
  ['rateLimited', '429'],
  ['siteUnavailable', '暂时无法'],
  ['adminOnly', '鉴权失败'],
])('登录弹窗区分 %s', async (key, expected) => {
  const modal = mount(AdminLoginModal, {
    props: { open: true, submitting: false, errorKey: 'admin.dashboard.adminAuth.errors.' + key },
    global: { stubs: { teleport: true } },
  })
  try {
    expect(modal.get('[role="alert"]').text()).toContain(expected)
  } finally {
    modal.unmount()
  }
})
