// @vitest-environment jsdom
import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import Schedule from '@/modules/admin/components/settings/NewAPIGroupRegistrationSettings.vue'

vi.mock('@/modules/auth/api/auth', () => ({ getAccessToken: () => null, handleAuthExpired: vi.fn(), isUnauthorizedApiResponse: () => false, authUnauthorizedErrorKey: 'auth.errors.unauthorized' }))
const scope = {workspaceAdminAccountId:'fixture',workspaceCreatedAt:'2026-11-27T01:00:00Z'}
const config = {...scope, enabled:true, time:'05:30'}
const recent = {scheduledAt:scope.workspaceCreatedAt, startedAt:scope.workspaceCreatedAt,status:'partial',
  newAPIGroupRegistration:{updated:1,unchanged:34,unconfirmed:2,issues:[
    {accountName:'do-not-show',accountId:'99009111',detail:'未发送 token=fixture-private',next:'下次重新检查'},
    {detail:'另一项',next:'稍后处理'},
  ]}}
const response = (v: unknown) => new Response(JSON.stringify(v))
const show = async (fetch: ReturnType<typeof vi.fn>) => {
  vi.stubGlobal('fetch',fetch)
  const w = mount(Schedule,{props:{scope}})
  await flushPromises()
  return w
}
afterEach(()=>vi.unstubAllGlobals())

it('reads only the current schedule and saves independently without triggering refresh or registration',async()=>{
  const fetch=vi.fn().mockResolvedValueOnce(response({...config,recentScheduled:recent})).mockResolvedValueOnce(response({...config,enabled:false,time:'22:01'}))
  const w=await show(fetch)
  expect(w.text()).toContain('已更新 1，无需更新 34，未确认 2')
  expect(w.text()).toContain('仅显示第一项未确认原因')
  expect(w.text()).not.toMatch(/do-not-show|99009111|fixture-private|另一项/)
  expect(w.get('input[type=time]').element).toHaveProperty('value','05:30')
  await w.get('input[type=checkbox]').setValue(false)
  await w.get('input[type=time]').setValue('22:01')
  await w.get('[data-save-registration]').trigger('click')
  await flushPromises()
  expect(fetch).toHaveBeenCalledTimes(2)
  const [path,options]=fetch.mock.calls[1]!
  expect(path).toMatch(/settings\/newapi-group-registration$/)
  expect(options.method).toBe('PUT')
  expect(JSON.parse(options.body)).toEqual({...scope,time:'22:01',enabled:false})
  expect(w.text()).toContain('已关闭定时登记，已有登记保留')
  expect(w.text()).not.toContain('下次会重新检查')
  expect(w.text()).toContain('计划已关闭，不再自动检查')
  w.unmount()
})

it('keeps the draft but blocks another save after uncertain delivery until reread',async()=>{
  const fetch=vi.fn().mockResolvedValueOnce(response({...config,recentScheduled:null})).mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(response({...config,time:'18:20',recentScheduled:null}))
  const w=await show(fetch)
  expect(w.text()).toContain('近两天没有执行记录')
  await w.get('input[type=time]').setValue('18:20')
  await w.get('[data-save-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('未能确认设置是否保存')
  expect(w.get('input[type=time]').element).toHaveProperty('value','18:20')
  expect(w.get('[data-save-registration]').attributes('disabled')).toBeDefined()
  await w.get('[data-read-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).not.toContain('未能确认')
  expect(fetch).toHaveBeenCalledTimes(3)
  w.unmount()
})
it('drops a late read even after switching back to the same workspace',async()=>{
  let done!:(value:Response)=>void
  const fetch=vi.fn().mockReturnValueOnce(new Promise<Response>(r=>done=r)).mockResolvedValueOnce(response({...config,time:'21:05',recentScheduled:null}))
  const w=await show(fetch)
  await w.setProps({switching:true})
  await w.setProps({switching:false})
  done(response({...config,recentScheduled:recent}))
  await flushPromises()
  expect(w.text()).not.toContain('无需更新 34')
  expect(w.get('input[type=time]').element).toHaveProperty('value','21:05')
  w.unmount()
})
it.each(['running','unknown','failed','skipped','success'] as const)('distinguishes %s and does not invent counts',async status=>{
  const fetch=vi.fn().mockResolvedValueOnce(response({...config,recentScheduled:{...recent,status,newAPIGroupRegistration:status==='success'?{updated:1,unchanged:1,unconfirmed:0}:undefined}}))
  const w=await show(fetch)
  expect(w.text()).toContain(({running:'正在检查分组',unknown:'结果未知',failed:'登记未完成',skipped:'本轮没有适用的对接',success:'已全部确认'})[status])
  if(status!=='success') expect(w.text()).not.toContain('未确认 0')
  w.unmount()
})

it('does not turn an unreadable record or malformed result into a success, or lose a valid plan',async()=>{
  const fetch=vi.fn()
    .mockResolvedValueOnce(response({...config,recentReadError:'读取中断',recentScheduled:null}))
    .mockResolvedValueOnce(response({...config,recentScheduled:{...recent,status:'success',newAPIGroupRegistration:{updated:'1'}}}))
    .mockResolvedValueOnce(response({...config,enabled:false,configError:'原登记设置无法读取，定时登记已暂停。',recentScheduled:null}))
  const w=await show(fetch)
  expect(w.text()).toContain('最近结果读取失败，读取中断')
  expect(w.text()).not.toContain('近两天没有执行记录')
  expect(w.get('input[type=time]').element).toHaveProperty('value','05:30')
  await w.get('[data-read-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('登记统计无法确认')
  expect(w.text()).not.toMatch(/已全部确认|已更新 1/)
  await w.get('[data-read-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('定时登记已暂停')
  expect(w.get('[data-save-registration]').attributes('disabled')).toBeUndefined()
  await w.get('input[type=time]').setValue('')
  expect(w.get('[data-save-registration]').attributes('disabled')).toBeDefined()
  expect(w.text()).toContain('请输入 00:00 至 23:59')
  expect(fetch).toHaveBeenCalledTimes(3)
  w.unmount()
})

it('shows failed reads without defaulting to enabled and never accepts a save for the wrong scope',async()=>{
  const fetch=vi.fn()
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce(response({...config,recentScheduled:null}))
    .mockResolvedValueOnce(response({...config,workspaceAdminAccountId:'other',time:'00:15'}))
  const w=await show(fetch)
  expect(w.text()).toContain('登记设置读取失败')
  expect(w.find('input').exists()).toBe(false)
  await w.get('[data-read-registration]').trigger('click')
  await flushPromises()
  await w.get('input[type=time]').setValue('00:15')
  await w.get('[data-save-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('未能确认设置是否保存')
  expect(w.text()).not.toContain('已保存，下次')
  expect(w.get('input[type=time]').element).toHaveProperty('value','00:15')
  w.unmount()
})

it('does not claim the schedule stayed off after losing an enable response',async()=>{
  const fetch=vi.fn().mockResolvedValueOnce(response({...config,enabled:false,recentScheduled:recent}))
    .mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(response({...config,recentScheduled:recent}))
  const w=await show(fetch)
  expect(w.text()).toContain('计划已关闭')
  await w.get('input[type=checkbox]').setValue(true)
  await w.get('[data-save-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('未能确认设置是否保存')
  expect(w.text()).not.toMatch(/计划已关闭|下次会重新检查|设置尚未保存/)
  await w.get('[data-read-registration]').trigger('click')
  await flushPromises()
  expect(w.text()).toContain('下次会重新检查')
  w.unmount()
})
