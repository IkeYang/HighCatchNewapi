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
import { formatNumber } from '@/lib/format'

import type { PoolId, Tab } from './types'

export function usePoolText() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const pools: Record<PoolId, string> = {
    R: t('Rapid access'),
    F: t('Quality flagship'),
    K: t('Official K'),
  }
  const names: Record<Tab, string> = {
    overview: t('Operations'),
    strategy: t('Routing policy'),
    simulate: t('Simulator'),
    recovery: t('Incidents and recovery'),
    history: t('Decisions and versions'),
    integrations: t('Data and budget'),
  }
  const words: Record<string, string> = {
    off: t('Off'),
    active: t('Active'),
    shadow: t('Shadow'),
    observe: t('Observation'),
    auto: t('Automatic'),
    manual: t('Manual'),
    native: t('Original scheduler'),
    fixed: t('Fixed shares'),
    primary: t('Primary'),
    reserve: t('Emergency only'),
    reserve_only: t('Emergency only'),
    pool_drain: t('Draining in this pool'),
    drain: t('Global soft exit'),
    paused: t('Paused'),
    zero_weight: t('Zero weight'),
    ready: t('Ready'),
    waiting: t('Waiting for traffic'),
    normal: t('Normal'),
    eligible: t('Eligible'),
    completed: t('Completed'),
    interrupted: t('Interrupted'),
    canceled: t('Canceled'),
    timeout: t('Timeout'),
    rejected: t('Rejected'),
    pending: t('Pending'),
    settled: t('Reconciled'),
    verified_bound: t('Verified ceiling'),
    unknown: t('Unverified'),
    unavailable: t('Unavailable'),
    new: t('New channel'),
    bad: t('Quality hold'),
    once: t('Recheck needed'),
    down: t('Offline'),
    healthy: t('Healthy'),
    open: t('Circuit open'),
    half_open: t('Confirming recovery'),
    reduced: t('Reduced admission'),
    relax: t('Backup in use'),
    rescue: t('Emergency routing'),
    loss: t('Projected loss'),
    thin: t('Low margin'),
    retry: t('Retry'),
    owner: t('Existing session'),
    no_route: t('No route'),
    hold: t('Stopped safely'),
    exhausted: t('Attempts exhausted'),
    last_resort_unhealthy: t('Last resort'),
    native_limited: t('Limited admission'),
    zero_target: t('No normal share'),
    missing_quality: t('Missing quality data'),
    missing_cost: t('Missing cost'),
    missing_cache: t('Missing cache data'),
    unknown_revenue: t('Missing net revenue'),
    credential_changed: t('Credential changed'),
    not_authorized: t('Unavailable for this model'),
    technical_hold: t('Technical hold'),
    quality_hold: t('Quality hold'),
    lower_delivery_tier: t('Delivery evidence is weaker'),
    pool_excluded: t('Excluded in this pool'),
    target_shortfall: t('Target shortfall'),
    first_below_target: t('First attempt below target'),
    cache_shortfall: t('Cache target out of reach'),
    quality_shortfall: t('Quality target out of reach'),
    hc_only: t('HighCatch only'),
    partial: t('Partial coverage'),
    whole_group: t('Entire group'),
    expired: t('Expired'),
    failed: t('Failed'),
    no_feasible_mix: t('No feasible mix'),
    solver_failed: t('Planning failed'),
    outage: t('Primary offline'),
    recovery: t('Recovery'),
    low_sample: t('Low sample'),
    equal_volume_assumption: t('Equal volume assumed'),
    buffer_unreachable: t('Buffer unavailable'),
    below_ideal_cache: t('Cache below ideal'),
    below_quality_goal: t('Quality below ideal'),
    preserve_risk_limit: t('Exposure cap retained'),
    review: t('Review'),
    advice: t('Suggested mix'),
    'quality-events': t('Quality checks'),
    'sub-rollups': t('Sub usage'),
    'cost-snapshots': t('Unit costs'),
    'revenue-snapshots': t('Net revenue'),
    settlements: t('Settlements'),
    binding: t('Entry binding'),
    draft: t('Draft'),
    publish: t('Publish'),
    rollback: t('Rollback'),
    mode: t('Mode'),
    admission: t('Admission'),
    defaults: t('Pool defaults'),
    dispatch: t('Sent'),
    intent: t('Reserved'),
    outcome: t('Attempt result'),
    final: t('Final delivery'),
    version: t('Version'),
    plan: t('Plan'),
    audit: t('Audit'),
    decisions: t('Decisions'),
    plans: t('Plans'),
    versions: t('Versions'),
    share_deficit: t('Behind target'),
    quality_standby: t('Quality handoff'),
    quality_rescue: t('Quality rescue'),
    quality_migration: t('Quality migration'),
    quality_migration_pending: t('Quality migration pending'),
    reserve_handover: t('Backup took over'),
    exposure_override: t('Exposure cap exceeded'),
    minimum_loss: t('Smallest expected loss'),
    unverified_margin: t('Margin unverified'),
    plan_unavailable: t('Plan unavailable'),
    delivery_regression: t('Delivery declined'),
    latency_regression: t('First token slowed'),
    deferred_budget: t('Waiting for budget'),
    queued: t('Queued'),
    started: t('Started'),
    claimed: t('Claimed'),
    manual_rate: t('Manual rate'),
    direct_key_billing: t('Supplier API'),
    supplier_api: t('Supplier API'),
    verified_rate: t('Verified rate'),
    approved_fallback: t('Confirmed fallback'),
    native_manual: t('Manual rate'),
    quality_api: t('Quality API'),
    quality_events: t('Quality API'),
    sub: t('SUB usage'),
    dmit_dual: t('Valid dual results'),
    dmit_window: t('Rolling quality during monitoring breaks'),
    dmit_key_rate: t('Effective rate'),
    cold_lower_bound: t('Waiting for data'),
    observed: t('Measured in V7'),
    sub_hourly_account_average: t('SUB group cache (historical)'),
    sub_account_all_groups_60m: t('SUB cache · All groups · 1h'),
    sub_hourly_model: t('SUB cache by model (historical)'),
    profile: t('Allocation and strategy'),
    below_quality_floor: t('Below the intelligence floor'),
    insufficient_cache: t('Insufficient cache contribution'),
    exposure_cap: t('Weak-channel exposure limit'),
  }
  const number = (n?: number | null) =>
    n == null ? '—' : formatNumber(n, locale)
  const pct = (n?: number | null) => (n == null ? '—' : `${number(n)}%`)
  // Procurement is denominated in the selected ISO currency, independent
  // of the console's quota conversion and display currency.
  const rate = (n?: number | null) =>
    n == null || !Number.isFinite(n)
      ? '—'
      : `${new Intl.NumberFormat(locale, { maximumFractionDigits: 6 }).format(n)}×`
  const money = (micros?: number | null, currency = 'CNY') =>
    micros == null
      ? '—'
      : new Intl.NumberFormat(locale, {
          style: 'currency',
          currency,
          minimumFractionDigits: 2,
          maximumFractionDigits: 6,
        }).format(micros / 1e6)
  const clock = (unix?: number | null) =>
    !unix
      ? '—'
      : new Intl.DateTimeFormat(locale, {
          month: '2-digit',
          day: '2-digit',
          hour: '2-digit',
          minute: '2-digit',
          hourCycle: 'h23',
          timeZone: 'Asia/Shanghai',
        }).format(unix * 1000)
  const word = (key?: string | null) =>
    key ? (words[key] ?? key.replaceAll('_', ' ')) : '—'
  return { number, pct, money, rate, clock, word, pools, names }
}
