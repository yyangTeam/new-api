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
import { useTranslation } from 'react-i18next'

import type { DeletedAccountAction } from '../types'

type DeletedAccountConsequenceProps = {
  action: DeletedAccountAction
}

export function DeletedAccountConsequence(
  props: DeletedAccountConsequenceProps
) {
  const { t } = useTranslation()

  if (props.action === 'restore') {
    return (
      <p>
        {t(
          'Restoring the account keeps its original ID and history. Sign in as usual, including any configured MFA. Old API and access keys cannot be reused.'
        )}
      </p>
    )
  }

  return (
    <p>
      {t(
        'Releasing the email makes it available for another account. The deleted account stays deleted and cannot be restored from this deletion record. Its history is not transferred.'
      )}
    </p>
  )
}
