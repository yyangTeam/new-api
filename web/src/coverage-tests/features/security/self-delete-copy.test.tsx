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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { AccountActionCard } from '@/features/security/components/account-action-card'
import { DeleteAccountDialog } from '@/features/security/components/dialogs/delete-account-dialog'

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => vi.fn(),
}))

afterEach(cleanup)

it('explains data retention and conditional recovery before self-deletion', async () => {
  const user = userEvent.setup()
  render(<AccountActionCard action='delete' username='claimant' />)

  expect(
    screen.getByText('Delete your account and revoke access')
  ).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Delete Account' }))

  expect(
    screen.getByRole('alertdialog', { name: 'Delete Account' })
  ).toHaveAccessibleDescription(
    'Deleting your account blocks sign-in and revokes access. Some account records and history may be retained.'
  )
  expect(
    screen.getByText(
      'Only eligible accounts can be restored with your approval and administrator support. Recovery is not guaranteed.'
    )
  ).toBeVisible()
})

it('asks for the username again after the self-deletion dialog reopens', async () => {
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const { rerender } = render(
    <DeleteAccountDialog open username='claimant' onOpenChange={onOpenChange} />
  )
  await user.type(screen.getByRole('textbox'), 'claimant')
  expect(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Delete Account',
    })
  ).toBeEnabled()

  rerender(
    <DeleteAccountDialog
      open={false}
      username='claimant'
      onOpenChange={onOpenChange}
    />
  )
  rerender(
    <DeleteAccountDialog open username='claimant' onOpenChange={onOpenChange} />
  )
  expect(screen.getByRole('textbox')).toHaveValue('')
  expect(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Delete Account',
    })
  ).toBeDisabled()
})
