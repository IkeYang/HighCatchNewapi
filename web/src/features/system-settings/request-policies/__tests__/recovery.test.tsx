import { cleanup, render, screen } from '@testing-library/react'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, it } from 'vitest'

import zh from '@/i18n/locales/zh.json'

import type { PolicyEvent } from '../api'
import { PolicyDecisionRecord } from '../decision-record'
import {
  displayedPolicyReason,
  recoverySummary,
  responseOutcome,
} from '../recovery'

afterEach(cleanup)

it('describes an intact attempt without implying that history was already cleaned', async () => {
  const i18n = createInstance()
  await i18n.init({
    lng: 'zh',
    resources: { zh },
    interpolation: { escapeValue: false },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <PolicyDecisionRecord
        events={[
          {
            attempt: 0,
            channel_id: 31,
            elapsed_ms: 0,
            decision: {
              action: 'binding',
              reason: 'cache_original_context_preserved',
              source: 'conversation_recovery',
            },
          },
        ]}
      />
    </I18nextProvider>
  )
  expect(
    screen.getByText(/先用原账号和原始上下文尝试，再考虑兜底/)
  ).toBeTruthy()
  expect(screen.queryByText(/已自动换渠道补救/)).toBeNull()
})

it('renders recovery and remedy in Chinese with the real locale bundle', async () => {
  const i18n = createInstance()
  await i18n.init({
    lng: 'zh',
    resources: { zh },
    interpolation: { escapeValue: false },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <PolicyDecisionRecord events={[failure, retry, success]} />
    </I18nextProvider>
  )
  expect(screen.getByText('已自动换渠道补救')).toBeTruthy()
  expect(screen.getByText(/拦截失败流，在首次交付前换渠道重试/)).toBeTruthy()
})
const failure = {
  attempt: 1,
  channel_id: 9,
  elapsed_ms: 50,
  decision: {
    action: 'delivery_failure',
    reason: 'upstream_response_failed',
    source: 'upstream',
  },
  delivery: {
    phase: 'before_delivery',
    response_status: 'failed',
    end_reason: 'eof',
    input_tokens: 100,
    output_tokens: 0,
    usage_estimated: false,
  },
} satisfies PolicyEvent
const retry: PolicyEvent = {
  ...failure,
  delivery: undefined,
  decision: {
    action: 'retry',
    reason: 'retry_before_delivery',
    source: 'scheduler',
  },
}
const success: PolicyEvent = {
  attempt: 2,
  channel_id: 12,
  elapsed_ms: 200,
  decision: {
    action: 'success',
    reason: 'request_completed',
    source: 'upstream',
  },
}
it('shows the failed channel, remedy and recovered outcome together', () => {
  render(<PolicyDecisionRecord events={[failure, retry, success]} />)
  expect(
    screen.getByText('Recovered by automatic channel switching')
  ).toBeTruthy()
  expect(
    screen.getByText(/Upstream explicitly reported a failed response.*#9/)
  ).toBeTruthy()
  expect(
    screen.getByText(
      /Withhold the failed stream and retry another channel before delivery.*#9/
    )
  ).toBeTruthy()
  expect(screen.getByText(/Request completed.*#12/)).toBeTruthy()
})
it('does not claim success for a scheduled retry or failed final attempt', () => {
  expect(recoverySummary([failure, retry])).toContain('scheduled')
  expect(
    recoverySummary([
      failure,
      retry,
      {
        ...success,
        decision: {
          action: 'stop',
          reason: 'attempt_budget_exhausted',
          source: 'scheduler',
        },
      },
    ])
  ).toContain('did not complete')
  expect(
    recoverySummary([
      {
        ...failure,
        delivery: { ...failure.delivery, phase: 'after_delivery' },
      },
    ])
  ).toContain('already delivered')
  expect(recoverySummary([success])).toBeNull()
})

it('identifies a successful same-channel retry without claiming a switch', () => {
  expect(recoverySummary([failure, retry, { ...success, channel_id: 9 }])).toBe(
    'Recovered by retrying the original channel'
  )
})

it('puts downstream cancellation ahead of an earlier failed attempt', () => {
  expect(
    recoverySummary([
      failure,
      retry,
      {
        ...success,
        decision: {
          action: 'stop',
          reason: 'request_context_done',
          source: 'system',
        },
      },
    ])
  ).toBe('Downstream connection ended; recovery stopped')
})

it('does not infer response success from a consumption log or a failed stream with HTTP 200', () => {
  expect(
    responseOutcome(undefined, { response_status: 'failed', status: 'error' })
  ).toBe('Response failed')
  expect(responseOutcome([failure, retry])).toBe(
    'Attempt failed; recovery pending'
  )
  expect(
    responseOutcome([success], { response_status: 'completed', status: 'ok' })
  ).toBe('Response completed')
  expect(responseOutcome()).toBeNull()
  expect(
    responseOutcome(undefined, {
      response_status: 'incomplete',
      status: 'error',
    })
  ).toBe('Response incomplete')
  expect(
    responseOutcome(undefined, {
      response_status: 'cancelled',
      status: 'error',
    })
  ).toBe('Response cancelled')
})

it('uses a same-attempt timeout to explain historical client_gone without guessing another attempt', () => {
  const cancelled = {
    ...failure,
    decision: {
      action: 'delivery_failure',
      reason: 'request_context_done',
      source: 'transport',
    },
  }
  const timeout = {
    ...retry,
    decision: {
      action: 'timeout',
      reason: 'first_delivery_budget',
      source: 'scheduler',
    },
  }
  expect(displayedPolicyReason(cancelled, [cancelled, timeout])).toBe(
    'scheduler_wait_timeout'
  )
  expect(
    displayedPolicyReason(cancelled, [cancelled, { ...timeout, attempt: 2 }])
  ).toBe('request_context_done')
})

it('renders scheduler cancellation and the preserved provider diagnostic without private content', async () => {
  const i18n = createInstance()
  await i18n.init({
    lng: 'zh',
    resources: { zh },
    interpolation: { escapeValue: false },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <PolicyDecisionRecord
        events={[
          {
            ...failure,
            decision: {
              action: 'delivery_failure',
              reason: 'scheduler_wait_timeout',
              source: 'scheduler',
            },
            diagnostic: {
              origin: 'scheduler',
              code: 'vendor_timeout_v2',
              type: 'provider_error',
              cancellation: 'scheduler_wait_timeout',
              fingerprint: 'abcd1234',
              details_redacted: true,
            },
          },
        ]}
      />
    </I18nextProvider>
  )
  expect(
    screen.getAllByText(/调度等待超时，非下游断开/).length
  ).toBeGreaterThan(0)
  expect(screen.getByText(/vendor_timeout_v2/)).toBeTruthy()
  expect(screen.getByText(/abcd1234/)).toBeTruthy()
  expect(screen.getByText(/原始错误详情已隐藏/)).toBeTruthy()
})
