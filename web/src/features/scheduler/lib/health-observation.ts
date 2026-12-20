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
import type { TFunction } from 'i18next'

import { schedulerLabel } from './labels'

export function healthObservationReason(reason: string, t: TFunction): string {
  switch (reason) {
    case 'scheduler_storage_unavailable':
      return t(
        'Scheduler persistence is unavailable. Check server storage before changing policies.'
      )
    case 'completed':
      return t('Task completed')
    case 'upstream_failure':
      return t('The upstream probe failed')
    case 'incomplete_output':
      return t('The probe returned incomplete output')
    case 'invalid_html':
      return t('The probe did not return complete HTML with SVG')
    case 'output_too_large':
      return t('The generated HTML exceeds the preview limit')
    case 'timeout':
      return t('The health probe timed out')
    case 'canceled':
      return t(
        'The health probe was canceled after a configuration or pool change'
      )
    case 'internal_error':
      return t('The health probe could not finish')
    case 'probe_models_empty':
    case 'probe_model_not_selected':
    case 'probe_models_not_selected':
      return t('Choose a shared probe model to enable health observation')
    case 'probe_protocol_unsupported':
      return t('This channel does not support HTML observation probes')
    case 'multikey_requires_split':
      return t(
        'Split multi-key channels into individual accounts before observation'
      )
    case 'probe_selected_models_unavailable':
      return t('No selected probe model is available on this account')
    default:
      return schedulerLabel(reason, t)
  }
}
