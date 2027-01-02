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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { read } from '../../pools/api'
import type { Pool } from '../../pools/types'
import Monitor from '../Monitor'
import {
  effectiveRate,
  validScore,
  type MonitorSummary,
  type Reading,
} from '../monitor-data'
import QualityDesk from '../QualityDesk'

vi.mock('../../pools/api', () => ({
  read: vi.fn(),
  change: vi.fn(),
  preview: vi.fn(),
  operationKey: () => 'stable-operation',
}))

const fp = '00000000-0000-4000-8000-000000000002'
const dual = '00000000-0000-4000-8000-000000000001'
const path = '/quality/monitor'
const asOf = '2026-12-30T10:22:00+08:00'
const row: Reading = {
  channel_id: 42,
  name: '<img src=x>',
  actual_model: 'A',
  status: 'ok',
  mode: 'normal',
  policy_version: 'pelican-final-v2',
  alert: false,
  active: false,
  in_monitoring_window: true,
  score: 1,
  valid_until: '2026-12-30T02:46:00Z',
  rate: 0.12,
  rate_valid_until: '2026-12-30T02:30:00Z',
  rate_change: null,
  fingerprint: 'pass',
  fingerprint_at: '2026-12-30T02:21:00Z',
  fingerprint_probe_id: fp,
  pelican: 'pass',
  pelican_at: '2026-12-30T02:01:00Z',
  probe_id: dual,
  next_fingerprint_at: null,
  next_pelican_at: null,
}

function snapshot(scores: Reading[] = [row], demo = false): MonitorSummary {
  return {
    demo,
    as_of: asOf,
    channels: new Set(scores.map((r) => r.channel_id)).size,
    combinations: scores.length,
    in_monitoring_window: true,
    open_alerts: scores.filter((r) => r.alert).length,
    in_progress: 0,
    scores,
  }
}

function setup(content = <Monitor userId={7} />) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  render(<QueryClientProvider client={client}>{content}</QueryClientProvider>)
  return userEvent.setup()
}

afterEach(() => {
  vi.mocked(read).mockReset()
  vi.restoreAllMocks()
})

it('reads only when expanded, even if replay configuration is unavailable', async () => {
  vi.mocked(read)
    .mockRejectedValueOnce(new Error())
    .mockResolvedValue(snapshot([]))
  const user = setup(
    <QualityDesk pool={{ pool_id: 'F' } as Pool} userId={7} disabled />
  )
  await screen.findByText('Failed to load scheduler')
  expect(read).toHaveBeenCalledTimes(1)
  const toggle = screen.getByRole('button', { name: /DMIT 1/ })
  expect(toggle).toHaveAttribute('aria-expanded', 'false')
  await user.click(toggle)
  expect(toggle).toHaveAttribute('aria-expanded', 'true')
  await screen.findByText('No Data')
  expect(read).toHaveBeenLastCalledWith(
    `${path}/summary`,
    expect.any(AbortSignal)
  )
})

it('expires scores and key rates independently, keeping zero and legacy values', () => {
  const now = Date.parse(asOf)
  expect(validScore({ ...row, score: 0 }, now)).toBe(0)
  expect(validScore({ ...row, score: 0.8 }, now)).toBeNull()
  expect(validScore({ ...row, status: 'missing' }, now)).toBeNull()
  expect(validScore({ ...row, score: null }, now)).toBeNull()
  expect(validScore({ ...row, valid_until: asOf }, now)).toBeNull()
  const old = { ...row, policy_version: 'pelican80-fp20-v1', score: 0.8 }
  expect(validScore(old, now)).toBe(0.8)
  expect(effectiveRate(row, now)).toBe(0.12)
  const later = Date.parse('2026-12-30T02:30:00Z')
  expect(effectiveRate(row, later)).toBeNull()
  expect(validScore(row, later)).toBe(1)
})

it('labels the frozen demo and preserves review and open alerts at night', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot(
      [
        { ...row, mode: 'review', alert: true, in_monitoring_window: false },
        { ...row, actual_model: 'B', score: 0, pelican: 'alert' },
        { ...row, actual_model: 'C', score: null },
        { ...row, actual_model: 'D', mode: 'watch', fingerprint: 'alert' },
      ],
      true
    )
  )
  setup()
  await screen.findByText('Offline demo')
  expect(screen.getByText('Manual review required')).toBeVisible()
  expect(screen.getByText('Alert still open')).toBeVisible()
  expect(screen.getByText('Overnight break')).toBeVisible()
  expect(screen.getByText('Pelican anomaly · 0')).toBeVisible()
  expect(screen.getByText('No valid score')).toBeVisible()
  expect(screen.getByText('Under observation')).toBeVisible()
  expect(screen.queryByText('Passed · 1')).toBeNull()
  expect(screen.queryByRole('img')).toBeNull()
  const buttons = screen.getAllByRole('button', {
    name: /monitoring costs|Pelican|Fingerprint/,
  })
  expect(buttons).toHaveLength(9)
  for (const button of buttons) {
    expect(button).toBeDisabled()
  }
})

it('fetches separate probe IDs and keeps the Pelican result after image expiry', async () => {
  const image = vi
    .spyOn(api, 'get')
    .mockRejectedValue({ response: { status: 404 } })
  vi.mocked(read).mockImplementation(async (url) => {
    if (url === `${path}/summary`) return snapshot()
    if (url === `${path}/probes/${fp}`) {
      return { probe_id: fp, scope: 'fp', image: false }
    }
    if (url === `${path}/probes/${dual}`) {
      return { probe_id: dual, scope: 'both', image: true, pelican: 'pass' }
    }
    throw new Error('unexpected path')
  })
  const user = setup()
  await user.click(await screen.findByRole('button', { name: /Fingerprint/ }))
  await screen.findByText('Fingerprint only')
  expect(image).not.toHaveBeenCalled()
  await user.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.click(screen.getByRole('button', { name: /Pelican/ }))
  await screen.findByText('Image missing or expired')
  expect(image).toHaveBeenCalledWith(
    `/api/channel/scheduler/v7${path}/images/${dual}`,
    expect.objectContaining({ responseType: 'blob' })
  )
  expect(screen.getByRole('dialog')).toHaveTextContent('Pelican · Passed')
})

it.each(['probe', 'image'])(
  'discards stale %s details and reloads the roster just once on a revision conflict',
  async (stage) => {
    const changed = { response: { status: 409 } }
    vi.spyOn(api, 'get').mockRejectedValue(changed)
    const request = vi.mocked(read).mockResolvedValueOnce(snapshot())
    if (stage === 'probe') {
      request.mockRejectedValueOnce(changed)
    } else {
      request.mockResolvedValueOnce({
        probe_id: dual,
        scope: 'both',
        image: true,
      })
    }
    request.mockRejectedValue(changed)
    const user = setup()
    await user.click(await screen.findByRole('button', { name: /Pelican/ }))
    await screen.findByText(
      'Channel list changed. Refresh to check the new revision.'
    )
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByRole('table')).toBeNull()
    expect(request.mock.calls.map(([url]) => url)).toEqual([
      `${path}/summary`,
      `${path}/probes/${dual}`,
      `${path}/summary`,
    ])
  }
)

it('loads the Beijing cost breakdown on demand and marks incomplete accounting', async () => {
  vi.mocked(read)
    .mockResolvedValueOnce(snapshot())
    .mockResolvedValueOnce({
      date: '2026-12-30',
      until_exclusive: asOf,
      total: {
        upstream_verified: 0.1,
        upstream_estimate_only: 0.05,
        judge_estimate_cny: 0.03,
        incomplete_rounds: 1,
        pending: 0,
        known_estimate_cny: 0.18,
      },
    })
  const user = setup()
  await user.click(
    await screen.findByRole('button', { name: /monitoring costs/ })
  )
  await screen.findByText('Some usage or cost data is missing.')
  expect(read).toHaveBeenLastCalledWith(
    `${path}/costs`,
    expect.any(AbortSignal)
  )
  expect(screen.getByRole('dialog')).toHaveTextContent('0.18')
})

it('hides a previous batch after a failed refresh instead of reporting failed probes', async () => {
  vi.mocked(read)
    .mockResolvedValueOnce(snapshot())
    .mockRejectedValueOnce(new Error())
  const user = setup()
  await user.click(await screen.findByRole('button', { name: 'Refresh' }))
  await screen.findByText('Monitoring source unavailable')
  expect(screen.queryByRole('table')).toBeNull()
  expect(screen.queryByText('Pelican anomaly')).toBeNull()
})

it('prioritizes reviews, combines channel and model filters and clears an empty result', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot(
      [
        { ...row, name: 'South' },
        {
          ...row,
          name: 'North',
          channel_id: 55,
          mode: 'review',
          alert: true,
          actual_model: 'B',
        },
        { ...row, name: 'South', mode: 'watch', actual_model: 'B' },
      ],
      true
    )
  )
  const user = setup()
  await screen.findByText('Manual review required')
  expect(screen.getAllByRole('row')[1]).toHaveTextContent('North')
  await user.click(screen.getByRole('button', { name: 'Needs attention' }))
  expect(screen.getAllByRole('row')).toHaveLength(3)
  await user.click(screen.getByRole('combobox', { name: 'Upstream' }))
  await user.click(await screen.findByRole('option', { name: /North/ }))
  expect(screen.getAllByRole('row')).toHaveLength(2)
  await user.click(screen.getByRole('combobox', { name: 'Actual Model' }))
  await user.click(await screen.findByRole('option', { name: 'A' }))
  expect(await screen.findByText('No matches')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Clear filters' }))
  expect(screen.getAllByRole('row')).toHaveLength(4)
  expect(read).toHaveBeenCalledTimes(1)
})

it('distinguishes expired scores from missing scores and a quiet night', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot(
      [
        { ...row, valid_until: asOf },
        {
          ...row,
          actual_model: 'B',
          valid_until: null,
          score: null,
          status: 'missing',
        },
      ],
      true
    )
  )
  setup()
  expect(await screen.findByText('Expired')).toBeVisible()
  expect(screen.getByText('Missing')).toBeVisible()
  expect(screen.getAllByText('No valid score')).toHaveLength(2)
  expect(screen.queryByText('Overnight break')).toBeNull()
})

it('drills down from the live status cards without another read or losing a valid zero', async () => {
  const data = snapshot(
    [
      { ...row, name: 'Review', mode: 'review', alert: true },
      {
        ...row,
        name: 'Open',
        channel_id: 43,
        alert: true,
        score: 0,
        pelican: 'alert',
      },
      {
        ...row,
        name: 'Working',
        channel_id: 44,
        active: true,
        score: null,
        status: 'missing',
      },
    ],
    true
  )
  data.in_progress = 1
  vi.mocked(read).mockResolvedValue(data)
  const user = setup()
  await screen.findByText('Manual review required')
  const alerts = screen.getByRole('button', { name: /Open alerts/ })
  await user.click(alerts)
  expect(screen.getAllByRole('row')).toHaveLength(3)
  expect(alerts).toHaveAttribute('aria-pressed', 'true')
  await user.click(screen.getByRole('button', { name: /Pending reviews/ }))
  expect(screen.getAllByRole('row')[1]).toHaveTextContent('Review')
  expect(screen.getAllByRole('row')).toHaveLength(2)
  await user.click(screen.getByRole('button', { name: /Tests in progress/ }))
  expect(screen.getAllByRole('row')[1]).toHaveTextContent('Working')
  await user.click(screen.getByRole('button', { name: /Valid combinations/ }))
  expect(screen.getByText('Pelican anomaly · 0')).toBeVisible()
  expect(screen.queryByText('Working')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Clear filters' }))
  expect(screen.getAllByRole('row')).toHaveLength(4)
  expect(read).toHaveBeenCalledTimes(1)
})

it('opens the exact dual round, never a standalone fingerprint or a model without access', async () => {
  const jump = vi.fn()
  vi.mocked(read).mockResolvedValue(
    snapshot([
      row,
      { ...row, channel_id: 43, actual_model: 'B' },
      { ...row, channel_id: 44, probe_id: null },
    ])
  )
  const user = setup(<Monitor userId={7} replay={{ models: ['A'], jump }} />)
  const actions = await screen.findAllByRole('button', {
    name: /Replay this round/,
  })
  expect(actions).toHaveLength(3)
  const enabled = actions.filter((b) => !b.hasAttribute('disabled'))
  expect(enabled).toHaveLength(1)
  await user.click(enabled[0])
  expect(jump).toHaveBeenCalledWith('A', dual)
})

it('uses the revision-checked group snapshot even without a detail id, with global data available separately', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot([{ ...row, name: 'Global roster' }], true)
  )
  const user = setup(
    <Monitor
      userId={7}
      group={[
        {
          ...row,
          name: 'Bound without details',
          probe_id: null,
          fingerprint_probe_id: null,
          score: null,
          status: 'missing',
          alert: true,
        },
      ]}
    />
  )
  expect(await screen.findByText('Bound without details')).toBeVisible()
  expect(screen.getByText('No valid score')).toBeVisible()
  expect(screen.getByText('Alert still open')).toBeVisible()
  expect(screen.queryByText('Global roster')).not.toBeInTheDocument()
  await user.click(
    screen.getByRole('button', { name: 'All monitored channels' })
  )
  expect(screen.getByText('Global roster')).toBeVisible()
  await user.click(
    screen.getByRole('button', { name: 'Bound accounts in this model' })
  )
  expect(screen.getByText('Bound without details')).toBeVisible()
  expect(read).toHaveBeenCalledTimes(1)
})

it('opens the revision-matched source from a gateway account and lets the operator clear the focus', async () => {
  vi.mocked(read).mockResolvedValue(snapshot([], true))
  const user = setup(
    <Monitor
      userId={7}
      initialUpstream={88}
      group={[
        { ...row, name: 'First' },
        { ...row, channel_id: 88, name: 'Selected' },
      ]}
    />
  )
  expect(
    await screen.findByRole('combobox', { name: 'Upstream' })
  ).toHaveTextContent('Selected')
  expect(screen.queryByText('First')).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Clear filters' }))
  expect(screen.getByText('First')).toBeVisible()
})

it('filters the live score breakdown by keyboard and separates valid zeros, partial scores and expired results', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot(
      [
        { ...row, name: 'Full' },
        { ...row, name: 'Zero', channel_id: 43, score: 0, pelican: 'alert' },
        {
          ...row,
          name: 'Legacy',
          channel_id: 44,
          policy_version: 'pelican80-fp20-v1',
          score: 0.8,
        },
        { ...row, name: 'Old', channel_id: 45, valid_until: asOf },
        { ...row, name: 'Malformed', channel_id: 46, score: 0.8 },
      ],
      true
    )
  )
  const user = setup()
  const valid = await screen.findByRole('button', {
    name: /Valid combinations/,
  })
  expect(valid).toHaveAccessibleName('Valid combinations 3 / 5')
  expect(screen.getByRole('button', { name: 'Perfect score 1' })).toBeVisible()
  const partial = screen.getByRole('button', { name: 'Partial score 1' })
  partial.focus()
  await user.keyboard('{Enter}')
  expect(partial).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByText('Historical score · 0.8')).toBeVisible()
  expect(
    screen.getByRole('progressbar', { name: 'Score · Legacy · A' })
  ).toHaveAttribute('aria-valuenow', '80')
  expect(screen.getByText(/Valid until.*10:46:00/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Zero score 1' }))
  expect(partial).toHaveAttribute('aria-pressed', 'false')
  expect(
    screen.getByRole('progressbar', { name: 'Score · Zero · A' })
  ).toHaveAttribute('aria-valuenow', '0')
  const unavailable = screen.getByRole('button', {
    name: 'Unavailable scores 2',
  })
  await user.click(unavailable)
  expect(screen.getByText('Expired')).toBeVisible()
  expect(screen.getByText('Invalid')).toBeVisible()
  expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  await user.click(unavailable)
  expect(screen.getAllByRole('row')).toHaveLength(6)
  expect(read).toHaveBeenCalledTimes(1)
})

it('updates the distribution and alert counts for the selected model before status filters', async () => {
  vi.mocked(read).mockResolvedValue(
    snapshot(
      [
        { ...row, name: 'Operator', alert: true },
        {
          ...row,
          name: 'Operator',
          actual_model: 'B',
          status: 'missing',
          score: null,
        },
      ],
      true
    )
  )
  const user = setup()
  await user.click(await screen.findByRole('button', { name: /Open alerts/ }))
  await user.click(screen.getByRole('combobox', { name: 'Actual Model' }))
  await user.click(await screen.findByRole('option', { name: 'B' }))
  expect(screen.getByRole('button', { name: /Open alerts/ })).toHaveTextContent(
    '0'
  )
  expect(screen.getByText('No matches')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Unavailable scores 1' }))
  expect(screen.getByText('Missing')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Perfect score 0' })).toBeVisible()
  expect(read).toHaveBeenCalledTimes(1)
})

it('shows the selected Pelican image and releases its URL when the dialog closes', async () => {
  const revokeObjectURL = vi.fn()
  vi.stubGlobal(
    'URL',
    class extends URL {
      static createObjectURL = () => 'blob:monitor-preview'
      static revokeObjectURL = revokeObjectURL
    }
  )
  try {
    vi.mocked(read).mockResolvedValueOnce(snapshot()).mockResolvedValueOnce({
      probe_id: dual,
      scope: 'both',
      image: true,
      pelican: 'pass',
      fingerprint: 'alert',
    })
    vi.spyOn(api, 'get').mockResolvedValue({
      data: new Blob([], { type: 'image/png' }),
    })
    const user = setup()
    await user.click(await screen.findByRole('button', { name: /Pelican/ }))
    expect(
      await screen.findByRole('img', { name: 'Original Pelican image' })
    ).toHaveAttribute('src', 'blob:monitor-preview')
    expect(screen.getByRole('dialog')).toHaveTextContent('Fingerprint · Failed')
    await user.keyboard('{Escape}')
    await waitFor(() =>
      expect(revokeObjectURL).toHaveBeenCalledWith('blob:monitor-preview')
    )
  } finally {
    vi.unstubAllGlobals()
  }
})
