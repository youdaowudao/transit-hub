import { afterEach, describe, expect, it, vi } from 'vitest'
import { readMainAccountCheckSettings, saveMainAccountCheckSettings } from '@/modules/admin/api/settings'
vi.mock('@/modules/auth/api/auth', () => ({ getAccessToken: () => null, handleAuthExpired: vi.fn(), isUnauthorizedApiResponse: () => false, authUnauthorizedErrorKey: 'auth.errors.unauthorized' }))
const scope = {workspaceAdminAccountId:'ws',workspaceCreatedAt:'2026-11-27T01:00:00Z'}
const record = {scheduledAt:scope.workspaceCreatedAt,startedAt:scope.workspaceCreatedAt,status:'failed',confirmedActive:1,confirmedMissing:2,unconfirmed:1,skipped:0}
const config = {enabled:true,times:['09:00','13:00','18:00','22:00']}
const fixture = {...scope,...config,recentScheduled:record}
afterEach(()=>vi.unstubAllGlobals())
describe('recent scheduled checks retain only safe new registration summary',()=>{
  const registration = {updated:1,unchanged:2,unconfirmed:1,issues:[{accountId:'12',accountName:'fixture account',detail:'主站未确认分组',next:'请核对'}, {detail:'另一个账号详情',next:'请刷新'}]}
  it.each(['read','save'])('keeps the original result and returns counts and first safe issue only on %s',async mode=>{
    vi.stubGlobal('fetch',vi.fn(async()=>new Response(JSON.stringify({...fixture,recentScheduled:{...record,newAPIGroupRegistration:registration}}))))
    const result = await (mode==='read'?readMainAccountCheckSettings(scope):saveMainAccountCheckSettings(scope,config))
    expect(result).toEqual({...fixture,recentScheduled:{...record,newAPIGroupRegistration:{updated:1,unchanged:2,unconfirmed:1,issues:[{detail:'主站未确认分组',next:'请核对'}]}}})
  })
  it('marks malformed optional summary only and keeps old records compatible',async()=>{
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({...fixture,recentScheduled:{...record,newAPIGroupRegistration:'invalid'}}))).mockResolvedValueOnce(new Response(JSON.stringify(fixture)))
    vi.stubGlobal('fetch',fetchMock)
    expect(await readMainAccountCheckSettings(scope)).toEqual({...fixture,recentScheduled:{...record,newAPIGroupRegistration:null}})
    expect(await readMainAccountCheckSettings(scope)).toEqual(fixture)
  })
})
