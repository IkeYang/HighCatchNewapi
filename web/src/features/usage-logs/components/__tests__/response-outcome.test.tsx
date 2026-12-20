import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { expect, it } from 'vitest'

import zh from '@/i18n/locales/zh.json'

import type { UsageLog } from '../../data/schema'
import { DetailsDialog } from '../dialogs/details-dialog'

it('shows failed response separately from consumption in the details heading', async () => {
  const i18n = createInstance()
  await i18n.init({
    lng: 'zh',
    resources: { zh },
    interpolation: { escapeValue: false },
  })
  const log: UsageLog = {
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 2,
    content: '',
    username: 'test',
    token_name: 'test',
    model_name: 'gpt-6-astra',
    quota: 1,
    prompt_tokens: 10,
    completion_tokens: 2,
    use_time: 3,
    is_stream: true,
    channel: 12,
    channel_name: '',
    token_id: 1,
    group: 'default',
    ip: '',
    request_id: 'test-request',
    upstream_request_id: '',
    other: JSON.stringify({
      stream_status: {
        status: 'error',
        response_status: 'failed',
        end_reason: 'handler_stop',
      },
    }),
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <I18nextProvider i18n={i18n}>
        <DetailsDialog
          open
          onOpenChange={() => undefined}
          log={log}
          isAdmin={false}
          isRoot={false}
        />
      </I18nextProvider>
    </QueryClientProvider>
  )
  const heading = await screen.findByRole('heading', { name: /日志详情/ })
  expect(within(heading).getByText('响应失败')).toBeVisible()
  expect(within(heading).getByText('消耗')).toBeVisible()
  expect(screen.getByText(/这是计费记录，响应并未成功完成/)).toBeVisible()
  client.clear()
})
