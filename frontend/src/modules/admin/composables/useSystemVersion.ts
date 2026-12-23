import { onBeforeUnmount, onMounted, ref } from 'vue'
import { getSystemVersion, type SystemVersionResponse } from '../api/system'

const refreshIntervalMs = 10 * 60_000

// 打开页面时读一次，之后每 10 分钟再读一次后端已查到的结果，让一直开着的页面也能显示新版本。
export const useSystemVersion = () => {
  const versionInfo = ref<SystemVersionResponse | null>(null)
  let timer: ReturnType<typeof setInterval> | undefined
  let readCount = 0
  let shownRead = 0

  const load = async (background = false) => {
    const currentRead = ++readCount
    try {
      const result = await getSystemVersion(background)
      // 已显示更晚一次读取的结果时，丢弃较早读取迟到的结果。
      if (currentRead < shownRead) return
      shownRead = currentRead
      versionInfo.value = result
    } catch {
      // 读取失败保留上次结果，不影响页面使用。
    }
  }

  onMounted(() => {
    void load()
    timer = setInterval(() => void load(true), refreshIntervalMs)
  })
  onBeforeUnmount(() => clearInterval(timer))

  return versionInfo
}
