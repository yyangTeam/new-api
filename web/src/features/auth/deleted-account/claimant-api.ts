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
import {
  clearPasswordEncryptionCache,
  encryptPassword,
} from '@/features/auth/lib/password-encryption'
import type { ApiResponse } from '@/features/auth/types'
import { api, type ApiRequestConfig } from '@/lib/api'

import type { DeletedAccountAction } from './types'

// These endpoints accept one-time proofs, not the browser's sign-in session.
const claimantRequestOptions: ApiRequestConfig = {
  anonymous: true,
  skipAuthRefresh: true,
  skipErrorHandler: true,
  disableDuplicate: true,
  adapter: 'fetch',
  withCredentials: false,
  withXSRFToken: false,
  fetchOptions: {
    mode: 'same-origin',
    redirect: 'error',
    cache: 'no-store',
    // Keep the Origin header required by the backend without sending the page URL.
    referrerPolicy: 'origin',
  },
}

type ClaimantPayload = {
  token: string
  action: DeletedAccountAction
  consent: true
  password: string
  totp_code?: string
}

export async function confirmDeletedAccount(
  payload: ClaimantPayload,
  encrypt: boolean,
  turnstileToken: string,
  signal: AbortSignal
): Promise<boolean> {
  const { password, ...claim } = payload
  try {
    const passwordFields = encrypt
      ? await encryptPassword(password, { ...claimantRequestOptions, signal })
      : { password }
    const { data } = await api.post<ApiResponse<{ email_required: boolean }>>(
      '/api/user/deleted-account/confirm',
      { ...claim, ...passwordFields },
      {
        ...claimantRequestOptions,
        signal,
        headers: turnstileToken
          ? { 'X-Turnstile-Token': turnstileToken }
          : undefined,
      }
    )
    const emailRequired = data?.data?.email_required
    if (data?.success === true && typeof emailRequired === 'boolean') {
      return emailRequired
    }
  } catch {
    // Axios errors can retain the submitted credentials in their configuration.
  }
  if (encrypt) clearPasswordEncryptionCache()
  throw new Error('Deleted account confirmation failed')
}

export async function confirmDeletedAccountEmail(
  token: string,
  signal: AbortSignal
): Promise<void> {
  try {
    const { data } = await api.post<ApiResponse>(
      '/api/user/deleted-account/confirm-email',
      { token },
      { ...claimantRequestOptions, signal }
    )
    if (data?.success === true) return
  } catch {
    // Do not surface credentials or raw error details from this request.
  }
  throw new Error('Deleted account confirmation failed')
}
