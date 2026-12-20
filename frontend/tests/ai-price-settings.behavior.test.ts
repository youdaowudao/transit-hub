// @vitest-environment jsdom
import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import SiteSettingsModal from '@/modules/admin/components/upstream/SiteSettingsModal.vue'
import type { UpstreamSite } from '@/modules/admin/types/upstream'

it('站点价格读取方式独立保存，保留余额预警及错误时原设置', async () => {
  const site = { id: 'fixture-site', name: 'Fixture', platform: 'sub2api', settings: { balanceThreshold: 12, priceAdapter: 'auto' } } as UpstreamSite
  const balance = vi.fn(async () => {})
  const price = vi.fn(async (_id, adapter) => { site.settings.priceAdapter = adapter })
  const wrapper = mount(SiteSettingsModal, { props: { open: true, site, saveSettings: balance, savePriceAdapter: price }, global: { stubs: { Teleport: true } } })
  const selection = wrapper.get('#price-adapter')
  expect((selection.element as HTMLSelectElement).value).toBe('auto')
  await selection.setValue('off')
  const savePrice = () => wrapper.findAll('button').find(b => b.text() === '保存价格读取方式')!
  await savePrice().trigger('click')
  await flushPromises()
  expect(price).toHaveBeenCalledWith('fixture-site', 'off')
  expect(balance).not.toHaveBeenCalled()
  expect(site.settings.balanceThreshold).toBe(12)
  expect(wrapper.text()).toContain('价格读取方式已保存')
  price.mockRejectedValueOnce(new Error('保存失败，请刷新本站设置'))
  await selection.setValue('sub_model_plaza')
  await savePrice().trigger('click')
  await flushPromises()
  expect(site.settings.priceAdapter).toBe('off')
  expect(wrapper.text()).toContain('保存失败，请刷新本站设置')
  expect(wrapper.text()).not.toContain('价格读取方式已保存')
  wrapper.unmount()
})
