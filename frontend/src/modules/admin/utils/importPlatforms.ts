export const catalogImportPlatforms = new Set(['openai', 'anthropic', 'gemini', 'grok', 'kimi', 'zhipu', 'deepseek', 'minimax'])
const importAccountPlatforms = new Set(['openai', 'anthropic', 'gemini', 'antigravity', 'grok', 'kimi', 'zhipu', 'deepseek', 'minimax'])

export const isImportAccountPlatform = (platform: string): boolean => importAccountPlatforms.has(platform.trim().toLowerCase())


export const isImportGroupCompatible = (accountPlatform: string, groupPlatform: string): boolean => {
  const platform = accountPlatform.trim().toLowerCase()
  const target = groupPlatform.trim().toLowerCase()
  return isImportAccountPlatform(platform) && (target === platform || target === 'composite')
}
