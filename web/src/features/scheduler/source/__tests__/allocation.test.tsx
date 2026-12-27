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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it } from 'vitest'

import en from '@/i18n/locales/en.json'

import type { Pool, Lane, Rules } from '../../pools/types'
import type { Allocation, Comparison, Profile } from '../allocation'
import { Compare } from '../AllocationDesk'

const i18n = i18next.createInstance()
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en }, initAsync: false })
})
afterEach(() => cleanup())

const rules: Rules = {
  thresholds: {
    first_pct: 99,
    final_pct: 99.5,
    q_pct: 95,
    cache_pct: 80,
    cache_ideal_pct: 81,
    buffer_pp: 1,
    failure_buffer_pp: 2.4,
  },
  limits: {
    new_pct: 100,
    bad_pct: 0,
    cumulative_pct: [0, 5, 15, 30],
    avoid_consecutive_weak: true,
  },
  weights: { cost: 1, quality: 1, cache: 1, risk_lambda: 0 },
  reserve_bp: 100,
}
const pool: Pool = {
  pool_id: 'R',
  version: 8,
  routing_version: 4,
  binding: {
    station_id: 's',
    sub_group_id: 42,
    hc_group: 'rapid',
    generation: 1,
  },
  models: {},
  drains: {},
  effective_modes: {},
  catalog: [],
  engine_mode: 'auto',
  token_valid: true,
  leader: true,
  ledger_ready: true,
  global_stop: false,
  last_request_at: 0,
  journal_pending: 0,
  reservations: 0,
  oldest_pending_ms: 0,
  trusted_ingress: true,
  defaults: rules,
}
function lane(id: number, q: number, cost: number, share: number): Lane {
  return {
    channel_id: id,
    source_id: `s${id}`,
    role: 'primary',
    credential_revision: 'test',
    target_bp: 0,
    actual_model: 'model-a',
    share,
    cost_micros: cost,
    cost_status: 'supplier_api',
    cache_pct: 90,
    first_pct: null,
    final_pct: null,
    q_pct: q,
    quality_n: 0,
    last_quality: 0,
    hold_until: 0,
    quality_state: 'normal',
    quality_source: 'manual',
    cache_source: 'manual',
    new: false,
    bad: false,
    low_sample: true,
    delivery_n: 0,
    reason: share ? 'eligible' : 'zero_target',
    mean_input: 0,
    pass_sets: 0,
  }
}
function view(): Allocation {
  function item(
    name: Profile,
    quality: number,
    calibrated: number,
    economy: number
  ) {
    const high = quality / 100
    return {
      name,
      weights: { quality, calibrated, economy },
      shares: [high, 1 - high, 0],
      peak: Math.max(high, 1 - high),
      sources: high ? 2 : 1,
      metrics: {
        cost: 0.07 + 0.01 * high,
        q: 95 + 5 * high,
        cache: 90,
        s: 99,
        full: null,
        risk: 0,
        weak_share: 0,
      },
      spread: 0.146 - 0.01 * high,
    } satisfies Comparison
  }
  const original = item('original', 0, 100, 0)
  return {
    pool_id: 'R',
    version: 8,
    routing_version: 4,
    model: 'model-a',
    selected: 'original',
    default_profile: 'original',
    overridden: false,
    effective_mode: 'active',
    group_scope: 2,
    live_scope: 1,
    group_digest: 'group',
    model_digest: 'model',
    updating: false,
    profiles: [
      item('conservative', 70, 20, 10),
      item('balanced', 35, 40, 25),
      item('aggressive', 10, 20, 70),
      original,
    ],
    actual: {
      count: 0,
      by_channel: {},
      window_seconds: 3600,
      excluded: 0,
      truncated: false,
    },
    plan: {
      pricing_basis: 'sub_rate_5',
      plan_id: 'a',
      config_version: 4,
      status: 'ready',
      warnings: [],
      input_digest: 'test',
      valid_until: 1234567,
      data_as_of: 1234555,
      scope: 'hc_only',
      weights_version: 'v6',
      currency: 'CNY',
      score_scale_micros: 1000000,
      revenue_micros: 216000,
      lanes: [
        lane(1, 100, 80000, 0),
        lane(2, 95, 70000, 1),
        lane(3, 80, 60000, 0),
      ],
      rules,
      plan: {
        profile: 'original',
        allocation_basis: {
          calibrated: [0, 1, 0],
          quality: [1, 0, 0],
          economy: [0, 1, 0],
          fallback: false,
          blocked: ['', '', 'below_quality_floor'],
        },
        status: 'advice',
        shares: [0, 1, 0],
        metrics: original.metrics,
        reference: null,
        cachePlan: null,
        projected: null,
        shortfall_pp: 0,
        required_pct: null,
        alerts: [],
      },
    },
  }
}

async function desk(data = view(), canWrite = true) {
  const user = userEvent.setup()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: ['/'] }),
    routeTree: createRootRoute({
      component: () => (
        <Compare
          data={data}
          pool={pool}
          canWrite={canWrite}
          disabled={false}
          refresh={() => {}}
        />
      ),
    }),
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
  await screen.findByRole('radiogroup')
  return user
}
const apply = () => screen.getByRole('button', { name: 'Apply strategy' })
it('previews the three objectives and their contributions without applying a profile', async () => {
  const user = await desk()
  expect(screen.getAllByRole('radio')).toHaveLength(3)
  expect(apply()).toBeDisabled()
  expect(screen.getByText('No first picks in this window')).toBeVisible()
  expect(screen.getByText('Lowest qualifying rate')).toBeVisible()
  expect(screen.getByText('Below the intelligence floor')).toBeVisible()
  await user.click(screen.getByText('Balanced'))
  expect(screen.getByRole('radio', { name: 'Balanced' })).toBeChecked()
  expect(screen.getByRole('img', { name: '#2 65%, #1 35%' })).toBeVisible()
  expect(screen.getByText('0% + 40% + 25%')).toBeVisible()
  expect(screen.getByText('35% + 0% + 0%')).toBeVisible()
  expect(screen.queryByRole('alertdialog')).toBeNull()
  await user.click(
    screen.getByRole('button', { name: 'Show calculation details' })
  )
  expect(await screen.findByText('= 65%')).toBeVisible()
  expect(screen.getByText('Cost first 25% × 100%')).toBeVisible()
  await user.click(apply())
  const confirm = await screen.findByRole('alertdialog')
  expect(
    within(confirm).getByText(/model-a.*Original calculation → Balanced/)
  ).toBeVisible()
  expect(within(confirm).getByRole('button', { name: 'Confirm' })).toBeEnabled()
})
it('moves between profiles using the keyboard and allows a preview-only user to inspect them', async () => {
  const user = await desk(view(), false)
  await user.click(screen.getByRole('radio', { name: 'Conservative' }))
  expect(screen.getByRole('img', { name: '#1 70%, #2 30%' })).toBeVisible()
  await user.keyboard('{ArrowRight}')
  expect(screen.getByRole('radio', { name: 'Balanced' })).toBeChecked()
  await user.keyboard('{ArrowRight}')
  expect(screen.getByRole('img', { name: '#2 90%, #1 10%' })).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Apply strategy' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Original calculation' }))
  expect(screen.getByText('Current target allocation')).toBeVisible()
})
it('keeps the observed share against the live target during a preview and disables stale writes', async () => {
  const data = view()
  data.actual.count = 10
  data.actual.by_channel = { 1: 1, 2: 9 }
  data.model_digest = ''
  const user = await desk(data)
  await user.click(screen.getByText('Aggressive'))
  expect(screen.getByText('90% (9)')).toBeVisible()
  expect(screen.getAllByText('-10 pp').length).toBeGreaterThan(0)
  expect(screen.getByText('10% (1)')).toBeVisible()
  expect(apply()).toBeDisabled()
})
it('never fabricates zero percentages for missing scores', async () => {
  const data = view()
  data.plan = null
  data.profiles.forEach((p) => {
    p.metrics = null
    p.shares = null
  })
  data.effective_mode = 'off'
  await desk(data)
  expect(screen.getAllByText('Waiting for data')).toHaveLength(3)
  expect(screen.getByText('No eligible mix yet')).toBeVisible()
  expect(screen.queryByRole('img')).toBeNull()
  expect(screen.queryByText('0%')).toBeNull()
})
