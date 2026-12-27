import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeAll, expect, it } from 'vitest'
import { I18nextProvider } from 'react-i18next'

import en from '@/i18n/locales/en.json'

import { parseImportBatch } from '../imports'
import { Members } from '../Members'
import type { Entry, Member, Policy } from '../types'
import { policySchema } from '../validation'

const row = (
  id: number,
  role: 'primary' | 'reserve' = 'primary',
  target_bp = 0
): Member => ({
  channel_id: id,
  role,
  target_bp,
  credential_revision: 'revision-' + id,
  source_id: 'upstream-' + id,
})
const entry = (id: number, name: string): Entry => ({
  channel_id: id,
  name,
  credential_revision: 'revision-' + id,
  groups: ['rapid'],
  models: ['model-1'],
  multi_key: false,
  enabled: true,
  supported: true,
})
const policy: Policy = {
  model: 'model-1',
  strategy: 'fixed',
  inherit: false,
  tariff_id: 'standard',
  unit_id: 'text-v1',
  currency: 'CNY',
  score_scale_micros: 1000000,
  reserve_bp: 100,
  thresholds: {
    first_pct: 99,
    final_pct: 99.5,
    q_pct: 95,
    cache_pct: 80,
    cache_ideal_pct: 81,
    buffer_pp: 1,
    failure_buffer_pp: 2.4,
  },
  weights: { cost: 1, quality: 1, cache: 1, risk_lambda: 0.0006 },
  limits: {
    new_pct: 100,
    bad_pct: 0,
    cumulative_pct: [0, 5, 15, 30],
    avoid_consecutive_weak: true,
  },
  members: [
    row(1, 'primary', 7000),
    row(2, 'primary', 3000),
    row(3, 'reserve'),
  ],
}

const sources = { en: { translation: en.translation } }
function Translations(props: { children: React.ReactNode }) {
  return <I18nextProvider i18n={i18next}>{props.children}</I18nextProvider>
}
beforeAll(async () => {
  await i18next.init({ lng: 'en', resources: sources, initAsync: false })
})
afterEach(() => cleanup())

it('preserves a standby channel at zero when switching its role', async () => {
  const user = userEvent.setup()
  const changes: Member[][] = []
  render(
    <Translations>
      <Members
        policy={policy}
        entries={[
          entry(1, 'Primary A'),
          entry(2, 'Primary B'),
          entry(3, 'Standby'),
        ]}
        disabled={false}
        onChange={(members) => changes.push(members)}
      />
    </Translations>
  )
  await user.click(screen.getByRole('combobox', { name: 'Role · Standby' }))
  await user.click(await screen.findByRole('option', { name: 'Primary' }))
  await waitFor(() =>
    expect(
      changes.at(-1)?.find((member) => member.channel_id === 3)
    ).toMatchObject({
      role: 'primary',
      target_bp: 0,
    })
  )
})

it('marks a rotated credential until the operator removes the stale membership', async () => {
  const user = userEvent.setup()
  const changes: Member[][] = []
  render(
    <Translations>
      <Members
        policy={policy}
        entries={[
          entry(1, 'Primary A'),
          { ...entry(2, 'Primary B'), credential_revision: 'new-revision' },
          entry(3, 'Standby'),
        ]}
        disabled={false}
        onChange={(members) => changes.push(members)}
      />
    </Translations>
  )
  expect(screen.getByRole('alert')).toHaveTextContent('credential changed')
  await user.click(
    screen.getByRole('button', { name: 'Remove outdated entries' })
  )
  await waitFor(() =>
    expect(changes.at(-1)?.map((member) => member.channel_id)).toEqual([1, 3])
  )
})

it('rejects fixed share totals that differ from one hundred percent', () => {
  const changed = {
    ...policy,
    members: [
      row(1, 'primary', 7000),
      row(2, 'primary', 2999),
      row(3, 'reserve'),
    ],
  }
  expect(policySchema.safeParse(changed).success).toBe(false)
  expect(policySchema.safeParse(policy).success).toBe(true)
})

it('rejects sensitive, malformed, and oversized imported batches', () => {
  expect(parseImportBatch('not json')).toBeNull()
  expect(
    parseImportBatch(
      JSON.stringify({
        producer: 'worker',
        events: [{ event_id: 'line', token: 'private' }],
      })
    )
  ).toBeNull()
  expect(parseImportBatch(' '.repeat(1024 * 1024 + 1))).toBeNull()
  expect(
    parseImportBatch(
      JSON.stringify({ producer: 'worker', events: [{ event_id: 'line' }] })
    )
  ).toMatchObject({ producer: 'worker' })
})
