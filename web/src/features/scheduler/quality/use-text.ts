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

import { toIntlLocale } from '@/i18n/languages'

import { usePoolText } from '../pools/labels'

export function useText(zone = 'Asia/Shanghai') {
  const { t, i18n } = useTranslation()
  const { number, word } = usePoolText()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const date = new Intl.DateTimeFormat(locale, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
    timeZone: zone,
  })
  const precision = new Intl.NumberFormat(locale, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  })
  const clock = (n?: number) => (n ? date.format(n) : '—')
  const decimal = (n?: number) => (n == null ? '—' : precision.format(n))
  const pct = (n?: number) => (n == null ? '—' : `${decimal(n)}%`)
  const labels: Record<string, string> = {
    synthetic: t('Synthetic exercise'),
    lab_estimate: t('Equal baseline estimate'),
    monitor: t('DMIT monitoring history'),
    archive: t('Five-minute archive'),
    dmit_v2: t('DMIT v2 history'),
    estimate: t('Real probes with the current V7 baseline estimate'),
    unconfigured: t('History reader not configured'),
    unavailable: t('Reader unavailable. Showing local evidence only.'),
    no_history: t('No probe history available'),
    missing_rule_inputs: t(
      'Some plans predate the recorded optimization inputs. No candidate allocation is shown for those intervals.'
    ),
    missing_policy: t(
      'No recorded policy for part of this period. Only observations and the candidate curve are available there.'
    ),
    missing_plan: t('Missing plan. Historical shares cannot be reconstructed.'),
    missing_session: t('No confirmed session evidence'),
    cold_start: t('Cold start from the first valid probe'),
    assumed_visibility: t('Observation time assumed for backfilled probes'),
    historical_mapping_missing: t('Historical mapping unavailable'),
    missing_dispatch: t('Missing first-placement evidence'),
    constraints_unavailable: t('Unconstrained targets only'),
    no_feasible_mix: t('No feasible allocation'),
    paused_rescue: t('All paused. Rescue only.'),
    limited_coverage: t('Partial coverage'),
    manual_override: t('Manual override'),
    real_traffic_disabled: t('Routing unchanged'),
    plan_unavailable: t('No current plan'),
    stale_snapshot: t('Snapshot expired. Refresh history.'),
    severe: t('Severe pause'),
    waiting_full_scores: t('Waiting for perfect scores'),
    awaiting_clearance: t('Waiting for upstream clearance'),
    clearance_unknown: t('Alert status unknown'),
    fast_drop: t('Fast reduction'),
    ramp: t('Gradual recovery'),
    full: t('Full weight'),
    hold: t('Hold weight'),
    reopened: t('Reopened'),
    curve: t('Curve weight'),
    normal: t('Normal'),
    reduced: t('Reduced weight'),
    increased: t('Increased weight'),
    expired: t('Expired'),
    missing: t('Missing'),
    invalid: t('Invalid'),
    stop: t('Paused'),
    fast: t('Fast reduction'),
    live: t('Live'),
    unknown: t('Unknown'),
  }
  return {
    number,
    decimal,
    pct,
    clock,
    describe: (code: string) => labels[code] ?? word(code),
  }
}
