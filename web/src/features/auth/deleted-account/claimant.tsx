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
import { Link } from '@tanstack/react-router'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { useStatus } from '@/hooks/use-status'

import { AuthLayout } from '../auth-layout'
import {
  confirmDeletedAccount,
  confirmDeletedAccountEmail,
} from './claimant-api'
import { ClaimantEmailForm } from './components/claimant-email-form'
import { ClaimantForm } from './components/claimant-form'
import type { ClaimantFormValues } from './lib/claimant-validation'

type ClaimantStep = 'claim' | 'email' | 'confirmed'

export function DeletedAccountClaimant() {
  const { t } = useTranslation()
  const { status, loading, error } = useStatus()
  const [step, setStep] = useState<ClaimantStep>('claim')
  const [pending, setPending] = useState(false)
  const [requestFailed, setRequestFailed] = useState(false)
  const operation = useRef<AbortController | null>(null)
  useEffect(() => () => operation.current?.abort(), [])

  const enabled =
    !error &&
    (status?.deleted_account_recovery_enabled ??
      status?.data?.deleted_account_recovery_enabled) === true
  const encrypt =
    (status?.password_login_encryption_enabled ??
      status?.data?.password_login_encryption_enabled) === true
  const turnstileRequired =
    (status?.turnstile_check ?? status?.data?.turnstile_check) === true
  const turnstileSiteKey =
    status?.turnstile_site_key ?? status?.data?.turnstile_site_key

  function changeStep(next: ClaimantStep): void {
    setRequestFailed(false)
    setStep(next)
  }

  async function submit(
    request: (signal: AbortSignal) => Promise<ClaimantStep>
  ): Promise<void> {
    if (operation.current) return
    const controller = new AbortController()
    operation.current = controller
    setPending(true)
    setRequestFailed(false)
    try {
      const next = await request(controller.signal)
      if (!controller.signal.aborted) changeStep(next)
    } catch {
      if (!controller.signal.aborted) setRequestFailed(true)
    } finally {
      operation.current = null
      if (!controller.signal.aborted) setPending(false)
    }
  }

  function submitClaim(
    values: ClaimantFormValues,
    turnstileToken: string
  ): Promise<void> {
    return submit(async (signal) => {
      const emailRequired = await confirmDeletedAccount(
        {
          token: values.token,
          action: values.action,
          consent: true,
          password: values.password,
          ...(values.totp_code ? { totp_code: values.totp_code } : {}),
        },
        encrypt,
        turnstileToken,
        signal
      )
      return emailRequired ? 'email' : 'confirmed'
    })
  }

  function submitEmail(token: string): Promise<void> {
    return submit(async (signal) => {
      await confirmDeletedAccountEmail(token, signal)
      return 'confirmed'
    })
  }

  let content: ReactNode
  if (step === 'confirmed') {
    content = (
      <Alert role='status'>
        <AlertTitle>{t('Confirmation received')}</AlertTitle>
        <AlertDescription>
          {t(
            'An administrator still needs to complete the requested action. This does not sign you in.'
          )}
        </AlertDescription>
      </Alert>
    )
  } else if (loading) {
    content = (
      <div role='status'>
        <LoadingState inline size='sm' message={t('Loading...')} />
      </div>
    )
  } else if (
    !enabled ||
    (step === 'claim' && turnstileRequired && !turnstileSiteKey)
  ) {
    content = (
      <Alert variant='destructive'>
        <AlertDescription>
          {t('Deleted account recovery is unavailable.')}
        </AlertDescription>
      </Alert>
    )
  } else if (step === 'email') {
    content = (
      <>
        <ClaimantEmailForm pending={pending} onSubmit={submitEmail} />
        <Button
          type='button'
          variant='outline'
          className='w-full'
          disabled={pending}
          onClick={() => changeStep('claim')}
        >
          {t('Back to recovery form')}
        </Button>
      </>
    )
  } else {
    content = (
      <>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Use the confirmation token provided by support. Not all deleted accounts are eligible for recovery.'
          )}
        </p>
        <ClaimantForm
          pending={pending}
          onSubmit={submitClaim}
          turnstileSiteKey={turnstileRequired ? turnstileSiteKey : undefined}
        />
        <Button
          type='button'
          variant='outline'
          className='w-full'
          disabled={pending}
          onClick={() => changeStep('email')}
        >
          {t('I already have an email confirmation code')}
        </Button>
      </>
    )
  }

  return (
    <AuthLayout>
      <div className='w-full space-y-4'>
        <h2 className='text-center text-2xl font-semibold tracking-tight sm:text-left'>
          {t('Deleted account recovery')}
        </h2>
        {requestFailed && (
          <Alert variant='destructive'>
            <AlertDescription>
              {t('Deleted account verification is unavailable or expired.')}
            </AlertDescription>
          </Alert>
        )}
        {content}
        <p className='text-center text-sm'>
          <Link
            to='/sign-in'
            className='hover:text-primary underline underline-offset-4'
          >
            {t('Back to login')}
          </Link>
        </p>
      </div>
    </AuthLayout>
  )
}
