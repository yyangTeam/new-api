/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, it, onTestFinished } from 'vitest'

import { SettingsPageProvider } from '@/features/system-settings/components/settings-page-context'
import {
  getOptionValue,
  useSystemOptions,
} from '@/features/system-settings/hooks/use-system-options'
import { RatioSettingsCard } from '@/features/system-settings/models/ratio-settings-card'
import { api } from '@/lib/api'

const groupDefaults = {
  GroupRatio: '{"default":1}',
  TopupGroupRatio: '{}',
  UserUsableGroups: '{"default":"Default group"}',
  GroupGroupRatio: '{}',
  AutoGroups: '[]',
  MaxTokenAutoGroups: 5,
  DefaultUseAutoGroup: false,
  GroupSpecialUsableGroup: '{}',
}

const modelDefaults = {
  ModelPrice: '{}',
  ModelRatio: '{}',
  CacheRatio: '{}',
  CreateCacheRatio: '{}',
  CompletionRatio: '{}',
  ImageRatio: '{}',
  AudioRatio: '{}',
  AudioCompletionRatio: '{}',
  ExposeRatioEnabled: false,
  BillingMode: '{}',
  BillingExpr: '{}',
  PluginBillingExpr: '{}',
}

function GroupPricingPage() {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  const { data } = useSystemOptions()
  if (!data) return null

  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      <RatioSettingsCard
        modelDefaults={modelDefaults}
        groupDefaults={getOptionValue(data.data, groupDefaults)}
        toolPricesDefault='{}'
        visibleTabs={['groups']}
      />
    </SettingsPageProvider>
  )
}

function deferResponse() {
  let resolve!: () => void
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

it('keeps a new group selectable with its description when a partial settings read returns late', async () => {
  const user = userEvent.setup()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const options = new Map(
    Object.entries(groupDefaults).map(([key, value]) => [key, String(value)])
  )
  const releaseRead = deferResponse()
  const releaseWrite = deferResponse()
  const originalAdapter = api.defaults.adapter
  onTestFinished(() => {
    api.defaults.adapter = originalAdapter
    releaseRead.resolve()
    releaseWrite.resolve()
    client.clear()
  })
  api.defaults.adapter = async (config) => {
    if (config.url !== '/api/option/') {
      throw new Error(`Unexpected request: ${config.url}`)
    }
    const response = { config, status: 200, statusText: 'OK', headers: {} }
    if (config.method === 'put') {
      const { key, value }: { key: string; value: string } = JSON.parse(
        config.data
      )
      if (key === 'UserUsableGroups') await releaseWrite.promise
      options.set(key, value)
      return { ...response, data: { success: true } }
    }

    const data = Array.from(options, ([key, value]) => ({ key, value }))
    if (
      options.get('GroupRatio') !== groupDefaults.GroupRatio &&
      options.get('UserUsableGroups') === groupDefaults.UserUsableGroups
    ) {
      await releaseRead.promise
    }
    return { ...response, data: { success: true, data } }
  }

  const page = (
    <QueryClientProvider client={client}>
      <GroupPricingPage />
    </QueryClientProvider>
  )
  const view = render(page)
  await user.click(await screen.findByRole('button', { name: 'Add group' }))
  const newGroup = within(screen.getAllByRole('row')[1])
  expect(
    newGroup.getByRole('checkbox', { name: 'User selectable' })
  ).toBeChecked()
  await user.type(
    newGroup.getByRole('textbox', { name: 'Group description' }),
    'Preview access'
  )

  await user.click(screen.getByRole('button', { name: 'Save group settings' }))
  await screen.findByRole('button', { name: 'Saving...' })
  releaseWrite.resolve()
  await screen.findByRole('button', { name: 'Save group settings' })
  releaseRead.resolve()
  await waitFor(() => expect(client.isFetching()).toBe(0))

  // Reopen the page to check the refreshed settings, not the original draft.
  view.unmount()
  render(page)
  const savedGroup = within((await screen.findAllByRole('row'))[1])
  expect(savedGroup.getByRole('textbox', { name: 'Group name' })).toHaveValue(
    'group_1'
  )
  expect(
    savedGroup.getByRole('checkbox', { name: 'User selectable' })
  ).toBeChecked()
  expect(
    savedGroup.getByRole('textbox', { name: 'Group description' })
  ).toHaveValue('Preview access')
})
