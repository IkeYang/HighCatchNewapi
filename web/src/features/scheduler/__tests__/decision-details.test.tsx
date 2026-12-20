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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'

import { PolicyDecisionRecord } from '@/features/system-settings/request-policies/decision-record'
import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import {
  RoutingDecisionDetails,
  SchedulerOutcomeDetails,
} from '../components/decision-details'
import { ModelGroupHealthStatus } from '../components/model-group-health'
import { SchedulerHistory } from '../components/scheduler-history'
import type { SchedulerChannel, SelectionDecision } from '../types'

const i18n = createInstance()
const clients: QueryClient[] = []
beforeAll(async () => {
  await i18n.init({ lng: 'en', resources: { en, zh }, initAsync: false })
})
afterEach(async () => {
  cleanup()
  clients.forEach((client) => client.clear())
  clients.length = 0
  vi.restoreAllMocks()
  await i18n.changeLanguage('en')
})
function wrapper(props: { children: ReactNode }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  return (
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    </I18nextProvider>
  )
}
const decision: SelectionDecision = {
  request_id: 'request-123',
  attempt: 2,
  selection_source: 'economic',
  replayable: true,
  replay_reason: 'portable_request',
  binding_state: 'binding_miss',
  truncated: true,
  candidates: [
    {
      channel_id: 1,
      name: 'Cheaper selected upstream',
      model: 'gpt-6-astra',
      group: 'default',
      selected: true,
      eligible: true,
      reason: 'lowest_rate',
      rate: 0.1,
      rate_source: 'api',
      priority: 0,
      weight: 1,
      in_flight: 0,
      max_concurrency: 2,
      health: 'healthy',
    },
    {
      channel_id: 2,
      name: 'Failed original upstream',
      model: 'gpt-6-astra',
      group: 'default',
      selected: false,
      eligible: false,
      reason: 'already_attempted',
      rate: 0.09,
      rate_source: 'api',
      priority: 0,
      weight: 1,
      in_flight: 0,
      max_concurrency: 2,
      health: 'open',
    },
  ],
}

it('shows selected and excluded dispatch candidates with request safety and truncation evidence', () => {
  render(<RoutingDecisionDetails decision={decision} />, { wrapper })
  expect(screen.getByText('Economic routing')).toBeInTheDocument()
  expect(screen.getByText('No existing session binding')).toBeInTheDocument()
  expect(
    screen.getByText(/Can retry before response commitment/)
  ).toBeInTheDocument()
  const table = screen.getByRole('table')
  expect(within(table).getByText('Selected')).toBeInTheDocument()
  expect(within(table).getByText('Excluded')).toBeInTheDocument()
  expect(
    within(table).getByText('Already attempted in this request')
  ).toBeInTheDocument()
  expect(screen.getByRole('status')).toHaveTextContent(
    'Candidate details were truncated'
  )
  expect(screen.getByRole('region')).toHaveAttribute('tabindex', '0')
})

it('keeps an interrupted user result separate from ignored upstream health', () => {
  render(
    <SchedulerOutcomeDetails
      outcome={{
        user_outcome: 'interrupted',
        health_outcome: 'ignored',
        attribution: 'undetermined',
        reason: 'interruption_cause_unconfirmed',
      }}
    />,
    { wrapper }
  )
  expect(screen.getByText('Interrupted')).toBeInTheDocument()
  expect(screen.getByText('Excluded from health metrics')).toBeInTheDocument()
  expect(screen.getByText('Cause unconfirmed')).toBeInTheDocument()
  expect(screen.queryByText('Success')).not.toBeInTheDocument()
})

it('opens and closes history details by keyboard while older records keep their fallback', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        items: [
          {
            id: 8,
            timestamp: 1793599350,
            type: 'selection',
            channel_id: 1,
            channel_name: 'Cheaper selected upstream',
            model: 'gpt-6-astra',
            group: 'default',
            reason: 'lowest_rate',
            decision,
          },
          {
            id: 7,
            timestamp: 1793599300,
            type: 'attempt',
            channel_id: 2,
            reason: 'failure',
            success: false,
          },
        ],
        page: 1,
        page_size: 20,
        total: 2,
      },
    },
  })
  render(<SchedulerHistory autoRefresh={false} />, { wrapper })
  const button = await screen.findByRole('button', {
    name: 'View scheduling event 8',
  })
  button.focus()
  await user.keyboard('{Enter}')
  expect(
    await screen.findByRole('dialog', { name: 'Scheduling event details' })
  ).toBeInTheDocument()
  expect(screen.getByText('request-123')).toBeInTheDocument()
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  expect(
    screen.getByText(
      'Legacy attempt result; user delivery was not recorded separately.'
    )
  ).toBeInTheDocument()
})

it('shows the exact open model/group without marking healthy groups as open', async () => {
  const user = userEvent.setup()
  const channel = {
    name: 'Mixed health upstream',
    health: 'open',
    policy: { mode: 'auto' },
    model_stats: [
      {
        model: 'gpt-6-astra',
        group: 'default',
        health: 'open',
        requests: 3,
        successes: 0,
        failures: 3,
        consecutive_failures: 3,
      },
      {
        model: 'gpt-6-astra',
        group: 'premium',
        health: 'healthy',
        requests: 2,
        successes: 2,
        failures: 0,
        consecutive_failures: 0,
      },
    ],
  } as SchedulerChannel
  render(<ModelGroupHealthStatus channel={channel} canOperate={false} />, {
    wrapper,
  })
  expect(screen.getByText('1 model/group circuits open')).toBeInTheDocument()
  await user.click(
    screen.getByRole('button', {
      name: 'View model/group health for Mixed health upstream',
    })
  )
  const dialog = screen.getByRole('dialog')
  expect(
    within(dialog).getByRole('row', { name: /gpt-6-astra default/ })
  ).toHaveTextContent('Soft exit after health failures')
  expect(
    within(dialog).getByRole('row', { name: /gpt-6-astra premium/ })
  ).toHaveTextContent('Healthy')
})

it('opens the same routing evidence from a request decision flow', async () => {
  const user = userEvent.setup()
  render(
    <PolicyDecisionRecord
      events={[
        {
          attempt: 2,
          elapsed_ms: 23,
          group: 'default',
          model: 'gpt-6-astra',
          routing: decision,
          decision: {
            action: 'select',
            reason: 'lowest_rate',
            source: 'routing',
          },
        },
      ]}
    />,
    { wrapper }
  )
  await user.click(
    screen.getByRole('button', { name: 'View decision details for attempt 2' })
  )
  expect(
    within(screen.getByRole('dialog')).getByText(
      'Already attempted in this request'
    )
  ).toBeInTheDocument()
})

it('renders empty candidates and unknown user results without implying health validation', () => {
  render(
    <>
      <RoutingDecisionDetails
        decision={{ ...decision, candidates: null, truncated: false }}
      />
      <SchedulerOutcomeDetails
        outcome={{
          user_outcome: 'unknown',
          health_outcome: 'ignored',
          attribution: 'undetermined',
          reason: 'outcome_missing_evidence',
        }}
      />
    </>,
    { wrapper }
  )
  expect(
    screen.getByText('No candidate details were recorded')
  ).toBeInTheDocument()
  expect(screen.getByText('Outcome unknown')).toBeInTheDocument()
  expect(
    screen.queryByText('Health awaiting validation')
  ).not.toBeInTheDocument()
})
