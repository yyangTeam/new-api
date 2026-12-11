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
import { generateKeyPairSync, privateDecrypt, webcrypto } from 'node:crypto'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { act, cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { DeletedAccountClaimant } from '@/features/auth/deleted-account/claimant'
import { confirmDeletedAccountEmail } from '@/features/auth/deleted-account/claimant-api'
import { clearPasswordEncryptionCache } from '@/features/auth/lib/password-encryption'
import { api } from '@/lib/api'
import * as authSession from '@/lib/auth-session'
import { STATUS_QUERY_KEY, type StatusData } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

const claimCode = `${'a'.repeat(42)}A`
const emailCode = `${'b'.repeat(42)}A`
const password = 'fixture-password'
let client: QueryClient

afterEach(() => {
  cleanup()
  client?.clear()
  clearPasswordEncryptionCache()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  useAuthStore.getState().auth.reset('idle')
})

function renderClaimant(status: StatusData = {}) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(STATUS_QUERY_KEY, {
    deleted_account_recovery_enabled: true,
    ...status,
  })
  const root = createRootRoute()
  const route = createRoute({
    getParentRoute: () => root,
    path: '/deleted-account',
    component: DeletedAccountClaimant,
  })
  const router = createRouter({
    routeTree: root.addChildren([route]),
    history: createMemoryHistory({ initialEntries: ['/deleted-account'] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return router
}

async function enterClaim(
  user: ReturnType<typeof userEvent.setup>,
  action: 'Restore account' | 'Release email'
) {
  await user.type(await screen.findByLabelText('Confirmation token'), claimCode)
  await user.type(screen.getByLabelText('Password', { exact: true }), password)
  await user.click(screen.getByRole('radio', { name: action }))
  await user.click(screen.getByRole('checkbox'))
}

it('requires fresh consent when the requested action changes', async () => {
  const post = vi.spyOn(api, 'post')
  const user = userEvent.setup()
  renderClaimant()
  await enterClaim(user, 'Restore account')
  const button = screen.getByRole('button', {
    name: 'Confirm requested action',
  })
  expect(button).toBeEnabled()

  await user.click(screen.getByRole('radio', { name: 'Release email' }))
  expect(screen.getByRole('radio', { name: 'Release email' })).toBeChecked()
  expect(screen.getByRole('checkbox')).not.toBeChecked()
  expect(button).toBeDisabled()
  expect(post).not.toHaveBeenCalled()
})

it('submits encrypted credentials and Turnstile in the request, without signing in', async () => {
  vi.stubGlobal('crypto', webcrypto)
  let solveChallenge: ((value: string) => void) | undefined
  vi.stubGlobal('turnstile', {
    render: (
      _element: HTMLElement,
      options: { callback: (value: string) => void }
    ) => {
      solveChallenge = options.callback
    },
  })
  const { publicKey, privateKey } = generateKeyPairSync('rsa', {
    modulusLength: 2048,
  })
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        kid: 'fixture-kid',
        public_key: publicKey.export({ type: 'spki', format: 'pem' }),
      },
    },
  })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { email_required: false } },
  })
  const user = userEvent.setup()
  const router = renderClaimant({
    password_login_encryption_enabled: true,
    turnstile_check: true,
    turnstile_site_key: 'fixture-site-key',
  })
  await enterClaim(user, 'Restore account')
  await user.type(
    screen.getByLabelText('Authenticator code (if enabled)'),
    '654321'
  )
  const submit = screen.getByRole('button', {
    name: 'Confirm requested action',
  })
  expect(submit).toBeDisabled()
  act(() => solveChallenge?.('turnstile-response'))
  await user.click(submit)

  expect(await screen.findByText('Confirmation received')).toBeVisible()
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/user/deleted-account/confirm',
    {
      token: claimCode,
      action: 'restore',
      consent: true,
      password_encrypted: expect.any(String),
      encryption_key_id: 'fixture-kid',
      totp_code: '654321',
    },
    expect.objectContaining({
      anonymous: true,
      skipAuthRefresh: true,
      withCredentials: false,
      headers: { 'X-Turnstile-Token': 'turnstile-response' },
    })
  )
  const { password_encrypted: encrypted } = post.mock.calls[0][1] as {
    password_encrypted: string
  }
  expect(
    privateDecrypt(
      { key: privateKey, oaepHash: 'sha256' },
      Buffer.from(encrypted, 'base64')
    ).toString()
  ).toBe(password)
  expect(router.state.location.href).toBe('/deleted-account')
  expect(useAuthStore.getState().auth.user).toBeNull()
  expect(screen.queryByLabelText('Confirmation token')).not.toBeInTheDocument()
})

it('requires a separate valid emailed code when the server requests email confirmation', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValueOnce({
      data: { success: true, data: { email_required: true } },
    })
    .mockResolvedValueOnce({ data: { success: true } })
  const user = userEvent.setup()
  renderClaimant()
  await enterClaim(user, 'Release email')
  await user.click(
    screen.getByRole('button', { name: 'Confirm requested action' })
  )

  const input = await screen.findByRole('textbox', {
    name: 'Email confirmation code',
  })
  expect(input).toHaveFocus()
  expect(
    screen.queryByLabelText('Password', { exact: true })
  ).not.toBeInTheDocument()
  const confirm = screen.getByRole('button', { name: 'Confirm email' })
  await user.type(input, 'wrong-code')
  await user.click(confirm)
  expect(
    await screen.findByText('Enter a valid email confirmation code.')
  ).toBeVisible()
  expect(post).toHaveBeenCalledTimes(1)
  await user.clear(input)
  await user.type(input, emailCode)
  await user.click(confirm)

  expect(await screen.findByText('Confirmation received')).toBeVisible()
  expect(post).toHaveBeenNthCalledWith(
    2,
    '/api/user/deleted-account/confirm-email',
    { token: emailCode },
    expect.objectContaining({ anonymous: true, skipAuthRefresh: true })
  )
})

it('shows the fixed unavailable message and clears credentials when confirmation is rejected', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: false, message: 'untrusted response details' },
  })
  const user = userEvent.setup()
  renderClaimant()
  await enterClaim(user, 'Restore account')
  await user.click(
    screen.getByRole('button', { name: 'Confirm requested action' })
  )

  expect(
    await screen.findByText(
      'Deleted account verification is unavailable or expired.'
    )
  ).toBeVisible()
  expect(
    screen.queryByText('untrusted response details')
  ).not.toBeInTheDocument()
  expect(screen.getByLabelText('Confirmation token')).toHaveValue('')
  expect(screen.getByLabelText('Password', { exact: true })).toHaveValue('')
  expect(post).toHaveBeenCalledTimes(1)
})

it('sends an anonymous email confirmation once even when the browser has an active session', async () => {
  const auth = useAuthStore.getState().auth
  auth.setBundle({
    access_token: 'existing-access-token',
    token_type: 'Bearer',
    access_expires_at: 4102444800,
    user: { id: 5, username: 'another-user', role: 1 },
    session: {
      sid: 'existing-session',
      current: true,
      login_method: 'password',
      ip: '',
      user_agent: '',
      created_at: 1,
      last_active_at: 1,
      expires_at: 4102444800,
    },
  })
  const refresh = vi
    .spyOn(authSession, 'refreshAuthentication')
    .mockResolvedValue({ kind: 'anonymous' })
  const fetch = vi.fn<
    NonNullable<NonNullable<typeof api.defaults.env>['fetch']>
  >(async () => new Response(null, { status: 401 }))
  const { env, baseURL } = api.defaults
  api.defaults.env = { ...env, fetch }
  api.defaults.baseURL = window.location.origin
  try {
    await expect(
      confirmDeletedAccountEmail(emailCode, new AbortController().signal)
    ).rejects.toThrow('Deleted account confirmation failed')

    expect(fetch).toHaveBeenCalledTimes(1)
    const request = fetch.mock.calls[0][0] as Request
    expect(request.method).toBe('POST')
    expect(new URL(request.url).pathname).toBe(
      '/api/user/deleted-account/confirm-email'
    )
    expect(new URL(request.url).search).toBe('')
    expect(await request.json()).toEqual({ token: emailCode })
    expect(request.headers.has('Authorization')).toBe(false)
    expect(request.credentials).toBe('omit')
    expect(request.redirect).toBe('error')
    expect(request.cache).toBe('no-store')
    expect(refresh).not.toHaveBeenCalled()
    expect(useAuthStore.getState().auth.session?.sid).toBe('existing-session')
  } finally {
    api.defaults.env = env
    api.defaults.baseURL = baseURL
  }
})

it('does not offer credentials when the recovery feature is disabled', async () => {
  renderClaimant({ deleted_account_recovery_enabled: false })

  expect(
    await screen.findByText('Deleted account recovery is unavailable.')
  ).toBeVisible()
  expect(screen.queryByLabelText('Confirmation token')).not.toBeInTheDocument()
  expect(screen.getByRole('link', { name: 'Back to login' })).toHaveAttribute(
    'href',
    '/sign-in'
  )
})
