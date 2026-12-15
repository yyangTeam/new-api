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
import type { Row } from '@tanstack/react-table'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { getDeletedAccountCases } from '@/features/users/api'
import { DataTableRowActions } from '@/features/users/components/data-table-row-actions'
import { UsersProvider } from '@/features/users/components/users-provider'
import type { User } from '@/features/users/types'
import { api } from '@/lib/api'

const target: User = {
  id: 42,
  username: 'deleted-claimant',
  display_name: 'Deleted claimant',
  role: 1,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
  DeletedAt: '2026-07-01T00:00:00Z',
  deleted_account_actions: ['restore', 'release_email'],
}
const deletionVersion = '9007199254740999'
const ticket = 'SUPPORT_4-2'
const caseId = '9007199254741001'
const endpoint = '/api/user/42/deleted-account'
const pendingCase = {
  id: caseId,
  action: 'restore',
  ticket,
  confirmed: false,
  expires_at: 4102444800,
}
let client: QueryClient

afterEach(() => {
  cleanup()
  client?.clear()
  vi.restoreAllMocks()
})

function caseResponse(cases: (typeof pendingCase)[]) {
  return {
    data: { success: true, data: { deletion_version: deletionVersion, cases } },
  }
}

function renderRow(overrides: Partial<User> = {}) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <DataTableRowActions
          row={{ original: { ...target, ...overrides } } as Row<User>}
        />
      </UsersProvider>
    </QueryClientProvider>
  )
}

async function openAction(
  user: ReturnType<typeof userEvent.setup>,
  name: string
) {
  await user.click(
    screen.getByRole('button', { name: 'Deleted account actions' })
  )
  await user.click(await screen.findByRole('menuitem', { name }))
}

it('does not offer a recovery menu for a legacy deleted account without eligible actions', () => {
  renderRow({ deleted_account_actions: undefined })
  expect(
    screen.queryByRole('button', { name: 'Deleted account actions' })
  ).not.toBeInTheDocument()
})

it('validates the support ticket and reveals the one-time code only until the dialog closes', async () => {
  const token = `${'x'.repeat(42)}A`
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(caseResponse([]))
    .mockResolvedValueOnce(caseResponse([pendingCase]))
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: { token } } })
  const user = userEvent.setup()
  renderRow({ deleted_account_actions: ['restore'] })
  await user.click(
    screen.getByRole('button', { name: 'Deleted account actions' })
  )
  expect(
    screen.queryByRole('menuitem', { name: 'Release email' })
  ).not.toBeInTheDocument()
  await user.click(
    await screen.findByRole('menuitem', { name: 'Restore account' })
  )
  const input = await screen.findByLabelText('Support ticket ID')
  await user.type(input, 'not a ticket')
  const create = screen.getByRole('button', {
    name: 'Create confirmation code',
  })
  await user.click(create)
  expect(
    await screen.findByText('Enter a valid support ticket ID')
  ).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await user.clear(input)
  await user.type(input, ticket)
  await user.click(create)

  expect(await screen.findByDisplayValue(token)).toBeVisible()
  expect(post).toHaveBeenCalledExactlyOnceWith(
    endpoint,
    { action: 'restore', deletion_version: deletionVersion, ticket },
    expect.objectContaining({ singleUseAuthorization: true })
  )
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByDisplayValue(token)).not.toBeInTheDocument()
  )
  await openAction(user, 'Restore account')
  expect(
    await screen.findByText('Waiting for claimant confirmation')
  ).toBeVisible()
  expect(screen.queryByDisplayValue(token)).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Complete restoration' })
  ).not.toBeInTheDocument()
  expect(get).toHaveBeenNthCalledWith(2, endpoint, expect.anything())
})

it.each([
  ['restore', 'Restore account', 'Complete restoration'],
  ['release_email', 'Release email', 'Complete email release'],
] as const)(
  'binds %s completion to a one-time proof for the selected case',
  async (action, label, completeText) => {
    const scope = `admin.user.deleted.${action}`
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === endpoint) {
        return caseResponse([{ ...pendingCase, action, confirmed: true }])
      }
      if (url === '/api/verify/methods') {
        return {
          data: {
            success: true,
            data: {
              scope,
              methods: [{ method: '2fa', available: true }],
              oauth_providers: [],
              password_encryption_enabled: false,
            },
          },
        }
      }
      throw new Error(`Unexpected GET ${url}`)
    })
    const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
      if (url === '/api/verify') {
        return {
          data: {
            success: true,
            data: {
              proof_token: 'one-use-proof',
              scope,
              method: '2fa',
              expires_at: 4102444800,
            },
          },
        }
      }
      if (url === `${endpoint}/complete`) return { data: { success: true } }
      throw new Error(`Unexpected POST ${url}`)
    })
    const user = userEvent.setup()
    renderRow()
    await openAction(user, label)
    await user.click(await screen.findByRole('button', { name: completeText }))
    const confirmation = await screen.findByRole('alertdialog')
    await user.click(within(confirmation).getByRole('button', { name: label }))

    const totp = await screen.findByLabelText(
      'Authenticator code or backup code'
    )
    expect(post).not.toHaveBeenCalled()
    await user.type(totp, '123456')
    await user.click(screen.getByRole('button', { name: 'Verify' }))

    await waitFor(() =>
      expect(post).toHaveBeenNthCalledWith(
        2,
        `${endpoint}/complete`,
        {
          action,
          deletion_version: deletionVersion,
          ticket,
          case_id: caseId,
        },
        expect.objectContaining({
          headers: { 'X-Security-Proof': 'one-use-proof' },
          singleUseAuthorization: true,
        })
      )
    )
    expect(post).toHaveBeenNthCalledWith(
      1,
      '/api/verify',
      expect.objectContaining({
        scope,
        context: {
          user_id: 42,
          deletion_version: deletionVersion,
          ticket,
          case_id: caseId,
        },
      }),
      expect.anything()
    )
  }
)

it.each([
  '0',
  '01',
  '+1',
  ' 1',
  '1 ',
  '1.5',
  '1e3',
  'case-4-2',
  '9223372036854775808',
])(
  'rejects a server case ID outside the canonical positive int64 contract: %s',
  async (id) => {
    vi.spyOn(api, 'get').mockResolvedValue(
      caseResponse([{ ...pendingCase, id }])
    )
    await expect(
      getDeletedAccountCases(target.id, new AbortController().signal)
    ).rejects.toThrow('Deleted account verification is unavailable or expired.')
  }
)

it('rejects a numeric deletion version instead of rounding it', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { deletion_version: Number(deletionVersion), cases: [] },
    },
  })
  await expect(
    getDeletedAccountCases(target.id, new AbortController().signal)
  ).rejects.toThrow('Deleted account verification is unavailable or expired.')
})

it('accepts the largest positive int64 without numeric conversion', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    caseResponse([{ ...pendingCase, id: '9223372036854775807' }])
  )
  await expect(
    getDeletedAccountCases(target.id, new AbortController().signal)
  ).resolves.toMatchObject({
    deletion_version: deletionVersion,
    cases: [{ id: '9223372036854775807' }],
  })
})

it('does not offer completion for an expired confirmation', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    caseResponse([{ ...pendingCase, confirmed: true, expires_at: 1 }])
  )
  const user = userEvent.setup()
  renderRow()
  await openAction(user, 'Restore account')
  expect(await screen.findByText('Expired')).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Complete restoration' })
  ).not.toBeInTheDocument()
})
