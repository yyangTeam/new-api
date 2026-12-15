import { describe, expect, test } from 'vitest'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import vi from '@/i18n/locales/vi.json'
import zh from '@/i18n/locales/zh.json'
import zhTW from '@/i18n/locales/zh-TW.json'

// Ported from upstream src/i18n/__tests__/usage-log-headers.test.ts, which
// reads the removed eager `resources` export; the fork loads locale JSON
// bundles lazily, so the same contract is checked against the files directly.
const localeBundles = {
  en,
  fr,
  ja,
  ru,
  vi,
  zhCN: zh,
  zhTW,
} as const

describe('common usage log table headers', () => {
  test.each(Object.entries(localeBundles))(
    '%s gives the Time and Timing columns different headers',
    (_locale, bundle) => {
      expect(bundle.translation.Timing).not.toBe(bundle.translation.Time)
    }
  )
})
