import { describe, expect, it } from 'vitest'
import type { DetectVerdict } from '../../chanshui/web/lib/api'
import {
  channelChips,
  effectiveClaudeDeepChecks,
  HUB_SCORING_VERSION,
  HUB_SCORING_VERSION_V12,
  HUB_SCORING_VERSION_V13,
} from '../../chanshui/web/lib/report-view'

const skipped = {
  name: 'signature_fresh',
  title: '现签 / 复签',
  pass: false,
  skipped: true,
  detail: '本次采样缺少可验证的签名时间'
}

function verdict(version: string, thinking: DetectVerdict['thinking']): DetectVerdict {
  return {
    scoring_version: version,
    claude_deep: { checks: [skipped] },
    thinking,
  } as DetectVerdict
}

describe('deep Claude signature display', () => {
  const fresh = { sig_fresh: true } as DetectVerdict['thinking']
  const stale = { sig_fresh: false } as DetectVerdict['thinking']
  const forged = { sig_forged: true, sig_forge_reason: '另一条采样的签名格式异常' } as DetectVerdict['thinking']

  it.each([fresh, stale, forged])('preserves the V13 deep sample in details and summary despite separate thinking evidence', (thinking) => {
    const report = verdict(HUB_SCORING_VERSION_V13, thinking)
    expect(effectiveClaudeDeepChecks(report)).toEqual([skipped])
    expect(channelChips(report).find(chip => chip.key === 'fresh')).toMatchObject({ state: 'unsure', value: '不定' })
  })

  it.each([HUB_SCORING_VERSION, HUB_SCORING_VERSION_V12])('keeps %s signature compatibility', (version) => {
    const staleReport = verdict(version, stale)
    expect(effectiveClaudeDeepChecks(staleReport)[0]).toMatchObject({ pass: false, skipped: false })
    expect(channelChips(staleReport).find(chip => chip.key === 'fresh')).toMatchObject({ state: 'no', value: '复签' })
    const freshReport = verdict(version, fresh)
    expect(effectiveClaudeDeepChecks(freshReport)).toEqual([skipped])
    expect(channelChips(freshReport).find(chip => chip.key === 'fresh')).toMatchObject({ state: 'ok', value: '是' })
  })

  it('keeps the V13 thinking fallback when no deep signature was checked', () => {
    const report = { ...verdict(HUB_SCORING_VERSION_V13, fresh), claude_deep: undefined }
    expect(channelChips(report).find(chip => chip.key === 'fresh')).toMatchObject({ state: 'ok', value: '是' })
  })
})
