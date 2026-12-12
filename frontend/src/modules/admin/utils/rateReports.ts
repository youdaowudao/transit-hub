import type { RateReportSettings } from '../types/notifications'

const clock = /^([01]\d|2[0-3]):[0-5]\d$/
const minutes = (value: string) => Number(value.slice(0, 2)) * 60 + Number(value.slice(3))
export const rateTimes = ({ start, end, intervalHours }: RateReportSettings): string[] => {
  if (!clock.test(start) || !(clock.test(end) || end === '24:00') ||
    start >= end || !Number.isInteger(intervalHours) || intervalHours < 1 || intervalHours > 24) return []
  const result: string[] = []
  for (let t = minutes(start); t < minutes(end); t += 60 * intervalHours) {
    result.push(String(Math.floor(t / 60)).padStart(2, '0') + ':' + start.slice(3))
  }
  return result
}
export const sameRateSettings = (a: RateReportSettings, b: RateReportSettings) =>
  a.enabled === b.enabled && a.start === b.start && a.end === b.end && a.intervalHours === b.intervalHours

// Report days use Singapore time (UTC+08), regardless of the device zone.
export const singaporeTime = (value: string | number) =>
  new Date((typeof value === 'string' ? Date.parse(value) : value) + 8 * 3_600_000).toISOString().slice(0, 19).replace('T', ' ')
export const reportClock = (settings: RateReportSettings, now: number) => {
  const today = singaporeTime(now).slice(0, 10)
  const midnight = Date.parse(today + 'T00:00:00+08:00')
  const slots = rateTimes(settings).map(t => midnight + minutes(t) * 60_000)
  const end = midnight + minutes(settings.end) * 60_000
  return {
    due: now < end ? slots.filter(t => t <= now).at(-1) : undefined,
    next: slots.find(t => t > now) ?? slots[0] + 86_400_000,
  }
}

// Date.parse truncates sub-millisecond digits. Keep them for ordering and the exclusive cutoff.
const fraction = (iso: string) => Number((iso.match(/\.(\d+)/)?.[1] ?? '').padEnd(9, '0'))
export const compareTime = (a: string, b: string) => Date.parse(a) - Date.parse(b) || fraction(a) - fraction(b)
