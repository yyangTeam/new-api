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
import { z } from 'zod'

import { deletedAccountActionSchema } from '../types'

const confirmationToken = z
  .string()
  .trim()
  .regex(/^[A-Za-z0-9_-]{43}$/)

export const claimantFormSchema = z.object({
  token: confirmationToken,
  action: deletedAccountActionSchema,
  consent: z.boolean().refine((checked) => checked),
  password: z.string().min(1).max(512),
  totp_code: z
    .string()
    .trim()
    .regex(/^(?:[0-9]{6})?$/),
})

export const claimantEmailFormSchema = z.object({ token: confirmationToken })

export type ClaimantFormValues = z.infer<typeof claimantFormSchema>
export type ClaimantEmailFormValues = z.infer<typeof claimantEmailFormSchema>
