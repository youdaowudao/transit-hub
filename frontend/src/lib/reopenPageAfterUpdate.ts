import { START_LOCATION, type Router } from 'vue-router'
import { setRouteError } from './routeError'

const siteReachable = async (): Promise<boolean> => {
  try {
    return (await fetch(import.meta.env.BASE_URL, { cache: 'no-store' })).ok
  } catch {
    return false
  }
}

// 系统更新后，一直没刷新的页面再点别的菜单时，旧版页面文件已不存在，菜单会点不动。
// 此时直接重新打开要去的页面，拿到新版本。服务暂时不可用，或刚打开就加载失败时只提示，避免反复刷新。
export const reopenPageAfterUpdate = (
  router: Router,
  openPage = (url: string) => window.location.assign(url),
) => {
  let loadError: unknown
  window.addEventListener('vite:preloadError', event => { loadError = event.payload })
  router.onError(async (error, to, from) => {
    if (error !== loadError) return
    if (from !== START_LOCATION && await siteReachable()) {
      openPage(router.resolve(to.fullPath).href)
      return
    }
    setRouteError(new Error('admin.system.errors.pageLoad'))
  })
}
