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
import { useCallback, useRef, useState } from 'react'
import { Controller, useForm, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { PasswordInput } from '@/components/password-input'
import { Turnstile } from '@/components/turnstile'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'

import {
  claimantFormSchema,
  type ClaimantFormValues,
} from '../lib/claimant-validation'
import { DeletedAccountConsequence } from './deleted-account-consequence'

type ClaimantFormProps = {
  pending: boolean
  turnstileSiteKey?: string
  onSubmit: (
    values: ClaimantFormValues,
    turnstileToken: string
  ) => Promise<void>
}

export function ClaimantForm(props: ClaimantFormProps) {
  const { t } = useTranslation()
  const form = useForm<ClaimantFormValues>({
    resolver: zodResolver(claimantFormSchema),
    defaultValues: { token: '', consent: false, password: '', totp_code: '' },
  })
  const { errors } = form.formState
  const action = useWatch({ control: form.control, name: 'action' })
  const consent = useWatch({ control: form.control, name: 'consent' })
  const challenge = useRef(0)
  const [challengeKey, setChallengeKey] = useState(0)
  const [turnstileToken, setTurnstileToken] = useState('')
  const updateTurnstileToken = useCallback(
    (token: string): void => {
      if (challenge.current === challengeKey) setTurnstileToken(token)
    },
    [challengeKey]
  )
  const expireTurnstileToken = useCallback(
    () => updateTurnstileToken(''),
    [updateTurnstileToken]
  )
  const waitingForTurnstile = !!props.turnstileSiteKey && !turnstileToken

  async function onSubmit(values: ClaimantFormValues): Promise<void> {
    if (props.pending || !values.consent || waitingForTurnstile) return
    if (props.turnstileSiteKey) {
      // Ignore late callbacks from the spent widget as we replace it.
      challenge.current += 1
      setChallengeKey(challenge.current)
      setTurnstileToken('')
    }
    form.resetField('token')
    form.resetField('password')
    form.resetField('totp_code')
    form.resetField('consent')
    await props.onSubmit(values, props.turnstileSiteKey ? turnstileToken : '')
  }

  return (
    <form
      method='post'
      autoComplete='off'
      noValidate
      aria-busy={props.pending}
      onSubmit={(event) => void form.handleSubmit(onSubmit)(event)}
    >
      <FieldGroup>
        <Field data-invalid={!!errors.token} data-disabled={props.pending}>
          <FieldLabel htmlFor='claimant-token'>
            {t('Confirmation token')}
          </FieldLabel>
          <Input
            {...form.register('token')}
            id='claimant-token'
            autoCapitalize='none'
            spellCheck={false}
            disabled={props.pending}
            aria-invalid={!!errors.token}
            aria-describedby={errors.token ? 'claimant-token-error' : undefined}
          />
          {errors.token && (
            <FieldError id='claimant-token-error'>
              {t('Enter a valid confirmation token.')}
            </FieldError>
          )}
        </Field>

        <Controller
          control={form.control}
          name='action'
          render={({ field }) => (
            <FieldSet disabled={props.pending}>
              <FieldLegend id='claimant-action' variant='label'>
                {t('Requested action')}
              </FieldLegend>
              <RadioGroup
                aria-labelledby='claimant-action'
                value={field.value ?? ''}
                disabled={props.pending}
                onBlur={field.onBlur}
                onValueChange={(value) => {
                  if (value === field.value) return
                  field.onChange(value)
                  form.resetField('consent')
                }}
              >
                <Field orientation='horizontal'>
                  <RadioGroupItem id='claimant-restore' value='restore' />
                  <FieldLabel htmlFor='claimant-restore'>
                    {t('Restore account')}
                  </FieldLabel>
                </Field>
                <Field orientation='horizontal'>
                  <RadioGroupItem id='claimant-release' value='release_email' />
                  <FieldLabel htmlFor='claimant-release'>
                    {t('Release email')}
                  </FieldLabel>
                </Field>
              </RadioGroup>
            </FieldSet>
          )}
        />

        {action && (
          <>
            <Alert id='claimant-consequence' role='status'>
              <AlertDescription>
                <DeletedAccountConsequence action={action} />
              </AlertDescription>
            </Alert>
            <Controller
              control={form.control}
              name='consent'
              render={({ field }) => (
                <Field orientation='horizontal' data-disabled={props.pending}>
                  <Checkbox
                    id='claimant-consent'
                    checked={field.value}
                    onCheckedChange={field.onChange}
                    onBlur={field.onBlur}
                    aria-describedby='claimant-consequence'
                    disabled={props.pending}
                  />
                  <FieldLabel htmlFor='claimant-consent'>
                    {t(
                      'I understand the consequences and confirm this action.'
                    )}
                  </FieldLabel>
                </Field>
              )}
            />
          </>
        )}

        <Field data-invalid={!!errors.password} data-disabled={props.pending}>
          <FieldLabel htmlFor='claimant-password'>{t('Password')}</FieldLabel>
          <PasswordInput
            {...form.register('password')}
            id='claimant-password'
            disabled={props.pending}
            aria-invalid={!!errors.password}
            aria-describedby={
              errors.password ? 'claimant-password-error' : undefined
            }
          />
          {errors.password && (
            <FieldError id='claimant-password-error'>
              {t('Enter your account password.')}
            </FieldError>
          )}
        </Field>

        <Field data-invalid={!!errors.totp_code} data-disabled={props.pending}>
          <FieldLabel htmlFor='claimant-totp'>
            {t('Authenticator code (if enabled)')}
          </FieldLabel>
          <Input
            {...form.register('totp_code')}
            id='claimant-totp'
            inputMode='numeric'
            disabled={props.pending}
            aria-invalid={!!errors.totp_code}
            aria-describedby={
              errors.totp_code
                ? 'claimant-totp-help claimant-totp-error'
                : 'claimant-totp-help'
            }
          />
          <FieldDescription id='claimant-totp-help'>
            {t(
              'If you enabled two-factor authentication, enter the 6-digit code from your authenticator app.'
            )}
          </FieldDescription>
          {errors.totp_code && (
            <FieldError id='claimant-totp-error'>
              {t('Enter a 6-digit authenticator code.')}
            </FieldError>
          )}
        </Field>

        {props.turnstileSiteKey && !props.pending && (
          <div className='space-y-2'>
            <Turnstile
              key={challengeKey}
              siteKey={props.turnstileSiteKey}
              onVerify={updateTurnstileToken}
              onExpire={expireTurnstileToken}
            />
            {waitingForTurnstile && (
              <p className='text-muted-foreground text-sm'>
                {t('Complete the human verification to continue.')}
              </p>
            )}
          </div>
        )}
        <Button
          type='submit'
          disabled={props.pending || !action || !consent || waitingForTurnstile}
        >
          {props.pending ? t('Confirming...') : t('Confirm requested action')}
        </Button>
      </FieldGroup>
    </form>
  )
}
