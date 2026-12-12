import type { NewAPIGroupRegistration } from '../types/mySites'
import { safeScopedErrorText } from './scopedErrorText'

const isObject = (value: unknown): value is Record<string, unknown> =>
  value != null && typeof value === 'object' && !Array.isArray(value)
const isCount = (value: unknown): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
const isText = (value: unknown): value is string => typeof value === 'string' && value.trim().length > 0 && value.length <= 512 && !/[\u0000-\u001f\u007f-\u009f]/.test(value)

// A scheduled summary never includes an account identity. Malformed counts are unknown.
export function parseNewAPIGroupRegistration(value: unknown): NewAPIGroupRegistration | null | undefined {
  if (value === undefined) return undefined
  if (!isObject(value) || !isCount(value.updated) || !isCount(value.unchanged) || !isCount(value.unconfirmed)) return null
  const issues: NonNullable<NewAPIGroupRegistration['issues']> = []
  if (value.issues !== undefined) {
    if (!Array.isArray(value.issues)) return null
    for (const issue of value.issues) {
      if (!isObject(issue) || !isText(issue.detail) || !isText(issue.next)
        || (issue.accountId !== undefined && !isText(issue.accountId))
        || (issue.accountName !== undefined && !isText(issue.accountName))) return null
      issues.push({
        detail: safeScopedErrorText(issue.detail),
        next: safeScopedErrorText(issue.next),
      })
    }
  }
  return { updated: value.updated, unchanged: value.unchanged, unconfirmed: value.unconfirmed,
    ...(issues.length ? { issues: issues.slice(0, 1) } : {}) }
}
