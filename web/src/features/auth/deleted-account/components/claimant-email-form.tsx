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
import { useEffect } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'

import {
  claimantEmailFormSchema,
  type ClaimantEmailFormValues,
} from '../lib/claimant-validation'

type ClaimantEmailFormProps = {
  pending: boolean
  onSubmit: (token: string) => Promise<void>
}

export function ClaimantEmailForm(props: ClaimantEmailFormProps) {
  const { t } = useTranslation()
  const {
    register,
    resetField,
    setFocus,
    handleSubmit,
    formState: { errors },
  } = useForm<ClaimantEmailFormValues>({
    resolver: zodResolver(claimantEmailFormSchema),
    defaultValues: { token: '' },
  })

  useEffect(() => setFocus('token'), [setFocus])

  async function onSubmit(values: ClaimantEmailFormValues): Promise<void> {
    if (props.pending) return
    resetField('token')
    await props.onSubmit(values.token)
  }

  return (
    <form
      method='post'
      autoComplete='off'
      noValidate
      aria-busy={props.pending}
      onSubmit={handleSubmit(onSubmit)}
    >
      <FieldGroup>
        <Field data-invalid={!!errors.token} data-disabled={props.pending}>
          <FieldLabel htmlFor='claimant-email-code'>
            {t('Email confirmation code')}
          </FieldLabel>
          <Input
            {...register('token')}
            id='claimant-email-code'
            autoCapitalize='none'
            spellCheck={false}
            disabled={props.pending}
            aria-invalid={!!errors.token}
            aria-describedby={
              errors.token
                ? 'claimant-email-code-help claimant-email-code-error'
                : 'claimant-email-code-help'
            }
          />
          <FieldDescription id='claimant-email-code-help'>
            {t(
              'Paste the code sent to the email address on the deleted account.'
            )}
          </FieldDescription>
          {errors.token && (
            <FieldError id='claimant-email-code-error'>
              {t('Enter a valid email confirmation code.')}
            </FieldError>
          )}
        </Field>
        <Button type='submit' disabled={props.pending}>
          {props.pending ? t('Confirming...') : t('Confirm email')}
        </Button>
      </FieldGroup>
    </form>
  )
}
