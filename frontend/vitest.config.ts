import path from 'node:path'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vitest/config'

const isCI = process.env.CI === 'true'
// Exercise the existing React report components alongside the Vue host.
const chanshuiAliases = Object.fromEntries([
  'lib/i18n', 'lib/i18n-rows', 'lib/i18n-rows-docs-admin', 'lib/i18n-rows-home', 'lib/i18n-rows-report', 'lib/error-i18n', 'lib/report-view', 'lib/model-picker', 'lib/knowledge-dates',
  'components/AnimatedNumber', 'components/ResultSkeleton', 'components/ErrorFold',
  'components/Hint', 'components/Icon', 'components/ProbeEvidence', 'components/ElapsedTime',
].map(name => [`@/${name}`, path.resolve(__dirname, '../chanshui/web', name)]))

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      ...chanshuiAliases,
      '@': path.resolve(__dirname, './src'),
    },
  },
  test: {
    environment: 'node',
    include: ['tests/**/*.test.ts'],
    pool: 'forks',
    ...(isCI ? {} : { maxWorkers: 2, minWorkers: 1 }),
    coverage: {
      provider: 'v8',
      reporter: ['text', 'json-summary'],
    },
  },
})
