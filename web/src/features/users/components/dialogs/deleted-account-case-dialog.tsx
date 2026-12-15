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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { useEffect, useId, useRef, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { DeletedAccountConsequence } from '@/features/auth/deleted-account/components/deleted-account-consequence'
import type { DeletedAccountAction } from '@/features/auth/deleted-account/types'
import type { DeletedAccountProofContext } from '@/features/auth/secure-verification'
import { toIntlLocale } from '@/i18n/languages'
import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import { getServerErrorMessage } from '@/lib/server-error-message'

import {
  completeDeletedAccountCase,
  getDeletedAccountCases,
  openDeletedAccountCase,
} from '../../api'
import { deletedAccountTicketSchema, type User } from '../../types'
import { useUsers } from '../users-provider'

interface DeletedAccountCaseDialogProps {
  user: Pick<User, 'id' | 'username'>
  action: DeletedAccountAction
  onClose: () => void
}

export function DeletedAccountCaseDialog(props: DeletedAccountCaseDialogProps) {
  const { t, i18n } = useTranslation()
  const { requestVerification, verificationActive, triggerRefresh } = useUsers()
  const [confirmation, setConfirmation] =
    useState<DeletedAccountProofContext | null>(null)
  const [now, setNow] = useState(Date.now)
  const [token, setToken] = useState<string | null>(null)
  const [isSaving, setIsSaving] = useState(false)
  const pending = useRef<AbortController | null>(null)
  const fieldId = useId()
  const form = useForm({
    resolver: zodResolver(deletedAccountTicketSchema),
    defaultValues: { ticket: '' },
  })
  const cases = useQuery({
    queryKey: ['users', props.user.id, 'deleted-account-cases'],
    queryFn: ({ signal }) => getDeletedAccountCases(props.user.id, signal),
    gcTime: 0,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    retry: false,
    meta: { errorToast: false },
  })
  const matchingCases =
    cases.data?.cases.filter((review) => review.action === props.action) ?? []
  const canChange =
    cases.isSuccess && !cases.isFetching && !verificationActive && !isSaving
  const confirmedCase =
    confirmation &&
    matchingCases.find(
      (review) =>
        cases.data?.deletion_version === confirmation.deletion_version &&
        review.id === confirmation.case_id &&
        review.ticket === confirmation.ticket &&
        review.confirmed &&
        review.expires_at * 1000 > now
    )
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const accountDescription = t('Account: {{username}} (ID: {{id}})', {
    username: props.user.username,
    id: props.user.id,
  })
  const isRestore = props.action === 'restore'
  const title = isRestore ? t('Restore account') : t('Release email')
  const confirmTitle = isRestore
    ? t('Confirm account restoration')
    : t('Confirm email release')
  const unavailableMessage = t(
    'Deleted account verification is unavailable or expired.'
  )

  useEffect(() => () => pending.current?.abort(), [])
  useEffect(() => {
    let nextExpiry = Infinity
    for (const review of cases.data?.cases ?? []) {
      const expiresAt = review.expires_at * 1000
      if (review.action === props.action && expiresAt > now) {
        nextExpiry = Math.min(nextExpiry, expiresAt)
      }
    }
    if (nextExpiry === Infinity) return
    const timer = window.setTimeout(
      () => setNow(Date.now()),
      Math.min(Math.max(nextExpiry - Date.now(), 0), 2_147_483_647)
    )
    return () => window.clearTimeout(timer)
  }, [cases.data, now, props.action])

  function closeDialog(): void {
    if (pending.current) return
    setToken(null)
    props.onClose()
  }

  // Neither the one-time confirmation code nor a security proof belongs in a mutation cache.
  async function runCaseChange(
    change: (signal: AbortSignal) => Promise<void>
  ): Promise<void> {
    if (pending.current || !canChange) return
    const controller = new AbortController()
    const signal = controller.signal
    pending.current = controller
    setIsSaving(true)
    try {
      await change(signal)
    } catch (error) {
      if (!signal.aborted) {
        handleServerError(AuthOperationError.from(error, unavailableMessage))
        void cases.refetch()
      }
    } finally {
      pending.current = null
      if (!signal.aborted) setIsSaving(false)
    }
  }

  async function submitTicket({ ticket }: { ticket: string }): Promise<void> {
    if (!cases.data || matchingCases.length > 0) return
    const deletionVersion = cases.data.deletion_version
    await runCaseChange(async (signal) => {
      const code = await openDeletedAccountCase(
        props.user.id,
        { action: props.action, deletion_version: deletionVersion, ticket },
        signal
      )
      signal.throwIfAborted()
      setToken(code)
    })
  }

  async function completeCase(): Promise<void> {
    if (!confirmation || !confirmedCase || !canChange || pending.current) return
    const context = confirmation
    const scope = `admin.user.deleted.${props.action}` as const
    await runCaseChange(async (signal) => {
      if (confirmedCase.expires_at * 1000 <= Date.now()) {
        throw new AuthOperationError(unavailableMessage)
      }
      const proof = await requestVerification({
        scope,
        context,
        title: confirmTitle,
        description: t(
          'Confirm your identity before changing the account {{username}}.',
          {
            username: props.user.username,
          }
        ),
      })
      signal.throwIfAborted()
      if (!proof) return
      if (confirmedCase.expires_at * 1000 <= Date.now()) {
        throw new AuthOperationError(unavailableMessage)
      }
      await completeDeletedAccountCase(
        props.user.id,
        {
          action: props.action,
          deletion_version: context.deletion_version,
          case_id: context.case_id,
          ticket: context.ticket,
        },
        proof.proof_token,
        signal
      )
      signal.throwIfAborted()
      toast.success(isRestore ? t('Account restored') : t('Email released'))
      props.onClose()
      triggerRefresh()
    })
    if (pending.current === null) setConfirmation(null)
  }

  return (
    <>
      <Dialog
        open={!confirmation && !verificationActive}
        onOpenChange={(open) => !open && closeDialog()}
        title={title}
        description={accountDescription}
        contentClassName='sm:max-w-lg'
        bodyClassName='space-y-4'
        showCloseButton={false}
        footer={
          <>
            {!token && cases.isSuccess && (
              <Button
                variant='outline'
                disabled={!canChange}
                onClick={() => void cases.refetch()}
              >
                {t('Refresh cases')}
              </Button>
            )}
            <Button variant='outline' disabled={isSaving} onClick={closeDialog}>
              {t('Close')}
            </Button>
          </>
        }
      >
        {token ? (
          <Field>
            <FieldLabel htmlFor={fieldId}>{t('Confirmation code')}</FieldLabel>
            <div className='flex gap-2'>
              <Input
                id={fieldId}
                value={token}
                readOnly
                autoComplete='off'
                className='font-mono text-xs'
              />
              <CopyButton
                value={token}
                variant='outline'
                tooltip={t('Copy confirmation code')}
              />
            </div>
            <FieldDescription>
              {t(
                'This code is shown only once. Share it privately with the account owner and ask them to enter it at {{path}}. Do not put the code in the support ticket.',
                { path: '/deleted-account' }
              )}
            </FieldDescription>
          </Field>
        ) : (
          <>
            <Alert>
              <AlertDescription>
                <DeletedAccountConsequence action={props.action} />
              </AlertDescription>
            </Alert>
            {(cases.isPending || cases.isFetching) && (
              <LoadingState className='min-h-24' />
            )}
            {!cases.isFetching && cases.isError && (
              <ErrorState
                title={t('Could not load deleted account cases')}
                description={getServerErrorMessage(
                  cases.error,
                  unavailableMessage
                )}
                onRetry={() => void cases.refetch()}
                className='min-h-0'
              />
            )}
            {!cases.isFetching &&
              cases.isSuccess &&
              matchingCases.length === 0 && (
                <form
                  className='space-y-3'
                  onSubmit={(event) =>
                    void form.handleSubmit(submitTicket)(event)
                  }
                >
                  <FieldGroup>
                    <Field
                      data-invalid={!!form.formState.errors.ticket}
                      data-disabled={isSaving}
                    >
                      <FieldLabel htmlFor={fieldId}>
                        {t('Support ticket ID')}
                      </FieldLabel>
                      <Input
                        id={fieldId}
                        maxLength={64}
                        autoComplete='off'
                        disabled={isSaving}
                        aria-invalid={!!form.formState.errors.ticket}
                        aria-describedby={`${fieldId}-hint`}
                        {...form.register('ticket')}
                      />
                      <FieldDescription id={`${fieldId}-hint`}>
                        {t(
                          'Enter 1–64 letters, digits, underscores, or hyphens. Do not enter personal information or credentials.'
                        )}
                      </FieldDescription>
                      {form.formState.errors.ticket && (
                        <FieldError>
                          {t('Enter a valid support ticket ID')}
                        </FieldError>
                      )}
                    </Field>
                  </FieldGroup>
                  <Button type='submit' disabled={!canChange}>
                    {t('Create confirmation code')}
                  </Button>
                </form>
              )}
            {!cases.isFetching &&
              cases.isSuccess &&
              matchingCases.length > 0 && (
                <ul className='space-y-3'>
                  {matchingCases.map((review) => {
                    const isExpired = review.expires_at * 1000 <= now
                    let status = t('Waiting for claimant confirmation')
                    if (isExpired) status = t('Expired')
                    else if (review.confirmed) status = t('Claimant confirmed')
                    return (
                      <li
                        key={review.id}
                        className='space-y-2 rounded-md border p-3'
                      >
                        <Badge variant='secondary'>{status}</Badge>
                        <p className='text-sm break-words'>
                          {t('Support ticket: {{ticket}}', {
                            ticket: review.ticket,
                          })}
                        </p>
                        <p className='text-muted-foreground text-sm'>
                          {t('Expires at {{time}}', {
                            time: new Date(
                              review.expires_at * 1000
                            ).toLocaleString(locale, {
                              dateStyle: 'medium',
                              timeStyle: 'short',
                            }),
                          })}
                        </p>
                        {review.confirmed && !isExpired && (
                          <Button
                            variant={isRestore ? 'default' : 'destructive'}
                            disabled={!canChange}
                            onClick={() => {
                              const deletionVersion =
                                cases.data?.deletion_version
                              if (!deletionVersion) return
                              setConfirmation({
                                user_id: props.user.id,
                                deletion_version: deletionVersion,
                                ticket: review.ticket,
                                case_id: review.id,
                              })
                            }}
                          >
                            {isRestore
                              ? t('Complete restoration')
                              : t('Complete email release')}
                          </Button>
                        )}
                      </li>
                    )
                  })}
                </ul>
              )}
          </>
        )}
      </Dialog>
      {confirmation && (
        <ConfirmDialog
          open={!verificationActive}
          onOpenChange={(open) =>
            !open && !pending.current && setConfirmation(null)
          }
          title={confirmTitle}
          desc={
            <div className='space-y-2'>
              <p>{accountDescription}</p>
              <p>
                {t('Support ticket: {{ticket}}', {
                  ticket: confirmation.ticket,
                })}
              </p>
              <DeletedAccountConsequence action={props.action} />
            </div>
          }
          confirmText={title}
          destructive={!isRestore}
          disabled={!canChange || !confirmedCase}
          handleConfirm={completeCase}
          isLoading={isSaving}
        />
      )}
    </>
  )
}
