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
import { useMutation } from '@tanstack/react-query'
import { FlaskConical, Plus, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview, usePoolQuery } from './api'
import { Block, Numeric, Pick, State } from './Fields'
import { usePoolText } from './labels'
import type { Example, Panel, Row, Simulation } from './types'

export default function Simulator(props: Panel) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState('')
  const samples = usePoolQuery<Example[]>(
    props,
    `/pools/${props.route.pool}/examples`,
    true,
    0,
    false
  )
  if (samples.isPending) {
    return <LoadingState message={t('Loading scheduler...')} />
  }
  if (!samples.data?.length) {
    return (
      <ErrorState
        title={t('Insufficient evidence')}
        onRetry={() => void samples.refetch()}
      />
    )
  }
  const list = [...samples.data]
  const plan = props.summary?.plan
  if (
    plan?.revenue_micros != null &&
    plan.lanes.length > 0 &&
    plan.lanes.every(
      (l) =>
        l.cost_micros != null &&
        l.q_pct != null &&
        l.cache_pct != null &&
        l.first_pct != null
    )
  ) {
    const scale = plan.score_scale_micros
    list.unshift({
      code: 'live',
      input: {
        group: props.route.pool,
        price: plan.revenue_micros / scale,
        accounts: plan.lanes.map((l) => ({
          id: `#${l.channel_id}`,
          cost: (l.cost_micros ?? 0) / scale,
          cache: l.cache_pct ?? 0,
          q: l.q_pct ?? 0,
          s: l.first_pct ?? 0,
          final: l.final_pct,
          state: l.quality_state === 'bad' ? 'bad' : l.quality_state,
          tokens: l.mean_input,
        })),
      },
    })
  }
  const chosen =
    list.find((e) => e.code === (selected || `Q1-${props.route.pool}`)) ??
    list[0]
  return (
    <div className='flex min-w-0 flex-col gap-4'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div className='flex items-center gap-2 text-sm font-medium'>
          <FlaskConical className='size-4' aria-hidden='true' />
          {t('Isolated simulation. No traffic, charges or policy changes.')}
        </div>
        <Pick
          compact
          label={t('Scenario')}
          items={list.map((e) => ({
            value: e.code,
            label: e.code === 'live' ? t('Current snapshot') : e.code,
          }))}
          value={chosen.code}
          onChange={setSelected}
        />
      </div>
      <Experiment key={chosen.code} {...props} example={chosen} />
    </div>
  )
}

function Experiment(props: Panel & { example: Example }) {
  const { t } = useTranslation()
  const { pct, number, word } = usePoolText()
  const snapshot = props.example.input
  const [accounts, setAccounts] = useState<Row[]>(snapshot.accounts)
  const [price, setPrice] = useState(snapshot.price ?? 0)
  const [users, setUsers] = useState(1)
  const [sessions, setSessions] = useState(100)
  const [scenario, setScenario] = useState('normal')
  const [fixed, setFixed] = useState<number[]>()
  const [buffer, setBuffer] = useState(snapshot.fastBuffer ?? 1)
  const [carry, setCarry] = useState(
    snapshot.carry ?? { cache: 0, tokens: 0, nextTokens: 1000 }
  )
  const [generation, setGeneration] = useState(0)
  const run = useMutation({
    mutationFn: async () => {
      const input = {
        ...snapshot,
        accounts,
        price,
        fixed: fixed?.map((v) => v / 100),
        rules:
          props.example.code === 'live'
            ? props.summary?.plan?.rules
            : undefined,
        fastBuffer: buffer,
        carry: carry.tokens ? carry : undefined,
      }
      const data = await preview<Simulation>(
        `/pools/${props.route.pool}/simulate`,
        { input, users, sessions, scenario }
      )
      return { generation, data }
    },
    retry: false,
    meta: { errorToast: false },
  })
  const clear = () => {
    setGeneration((i) => i + 1)
    run.reset()
  }
  const patch = (i: number, changes: Partial<Row>) => {
    clear()
    setAccounts((a) => a.map((v, j) => (j === i ? { ...v, ...changes } : v)))
  }
  const data = run.data?.generation === generation ? run.data?.data : undefined
  const mismatch = Boolean(
    fixed && Math.round(fixed.reduce((a, b) => a + b, 0) * 100) !== 10000
  )
  const original = props.example.survey
  const valid =
    accounts.every(
      (a) =>
        a.cost >= 0 &&
        Number.isFinite(a.cost) &&
        [a.q, a.cache, a.s, a.final ?? 100].every((n) => n >= 0 && n <= 100)
    ) &&
    price >= 0 &&
    users >= 1 &&
    users <= 50 &&
    sessions >= 1 &&
    sessions <= 100
  const result = data?.plan
  const originalApplies =
    accounts.length === snapshot.accounts.length &&
    accounts.every((a, i) => a.id === snapshot.accounts[i].id)
  return (
    <div className='grid min-w-0 items-start gap-4 xl:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)]'>
      <Block
        title={t('Scenario inputs')}
        description={t(
          'Cost already includes cache discounts and failed attempts.'
        )}
      >
        <div className='grid gap-3 sm:grid-cols-2'>
          <Numeric
            label={t('Net revenue per unit')}
            max={1000000}
            step={0.001}
            value={price}
            onChange={(v) => {
              clear()
              setPrice(v)
            }}
          />
          <Pick
            label={t('Scenario')}
            value={scenario}
            items={[
              'normal',
              'outage',
              'loss',
              'unknown',
              'reserve',
              'expired',
              'recovery',
            ].map((v) => ({ value: v, label: word(v) }))}
            onChange={(v) => {
              clear()
              setScenario(v)
            }}
          />
          <Numeric
            label={t('Customers')}
            value={users}
            min={1}
            max={50}
            step={1}
            onChange={(v) => {
              clear()
              setUsers(v)
            }}
          />
          <Numeric
            label={t('Sessions per customer')}
            value={sessions}
            min={1}
            max={100}
            step={1}
            onChange={(v) => {
              clear()
              setSessions(v)
            }}
          />
          {props.route.pool === 'R' && (
            <>
              <Numeric
                label={t('Fixed input tokens')}
                value={carry.tokens}
                max={1e12}
                step={1}
                onChange={(v) => {
                  clear()
                  setCarry({ ...carry, tokens: v })
                }}
              />
              <Numeric
                label={t('Fixed cache (%)')}
                value={carry.cache}
                onChange={(v) => {
                  clear()
                  setCarry({ ...carry, cache: v })
                }}
              />
              <Numeric
                label={t('New input tokens')}
                value={carry.nextTokens}
                max={1e12}
                step={1}
                onChange={(v) => {
                  clear()
                  setCarry({ ...carry, nextTokens: v })
                }}
              />
              <Numeric
                label={t('Normal buffer (pp)')}
                value={buffer}
                max={20}
                onChange={(v) => {
                  clear()
                  setBuffer(v)
                }}
              />
            </>
          )}
        </div>
        <div className='flex max-h-[28rem] flex-col gap-3 overflow-y-auto px-1 py-1'>
          {accounts.map((a, i) => (
            <div
              key={a.id}
              className='bg-muted/40 flex flex-col gap-2 rounded-lg p-3'
            >
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <strong>{a.id}</strong>
                <div className='flex items-center gap-1'>
                  <Pick
                    compact
                    label={`${a.id} · ${t('Status')}`}
                    value={a.state}
                    onChange={(v) => patch(i, { state: v })}
                    items={['normal', 'new', 'once', 'bad', 'down'].map(
                      (v) => ({ value: v, label: word(v) })
                    )}
                  />
                  <Button
                    variant='ghost'
                    size='icon'
                    disabled={accounts.length === 1}
                    aria-label={`${t('Remove')} ${a.id}`}
                    onClick={() => {
                      clear()
                      setFixed(undefined)
                      setAccounts(accounts.filter((_, j) => i !== j))
                    }}
                  >
                    <Trash2 aria-hidden='true' />
                  </Button>
                </div>
              </div>
              <div className='grid grid-cols-2 gap-2 sm:grid-cols-3'>
                <Numeric
                  label={t('Unit cost')}
                  step={0.001}
                  max={1e6}
                  value={a.cost}
                  onChange={(v) => patch(i, { cost: v })}
                />
                <Numeric
                  label={t('Cache (%)')}
                  value={a.cache}
                  onChange={(v) => patch(i, { cache: v })}
                />
                <Numeric
                  label={t('Quality (%)')}
                  value={a.q}
                  onChange={(v) => patch(i, { q: v })}
                />
                <Numeric
                  label={t('First attempt (%)')}
                  value={a.s}
                  onChange={(v) => patch(i, { s: v })}
                />
                <Numeric
                  label={t('Complete delivery (%)')}
                  value={a.final ?? Number.NaN}
                  onChange={(v) => patch(i, { final: v })}
                />
                {fixed && (
                  <Numeric
                    label={`${t('Target')} (%)`}
                    value={fixed[i]}
                    onChange={(v) => {
                      clear()
                      setFixed(fixed.map((x, j) => (i === j ? v : x)))
                    }}
                  />
                )}
              </div>
            </div>
          ))}
        </div>
        <div className='flex flex-wrap gap-2'>
          <Button
            size='sm'
            variant='outline'
            disabled={accounts.length >= 100}
            onClick={() => {
              clear()
              setFixed(undefined)
              setAccounts([
                ...accounts,
                {
                  id: `C${String(generation + 100)}`,
                  state: 'normal',
                  cost: 0.1,
                  q: 99,
                  cache: 90,
                  s: 99.9,
                  final: 99.97,
                },
              ])
            }}
          >
            <Plus aria-hidden='true' />
            {t('Add channel')}
          </Button>
          {original && originalApplies && (
            <Button
              size='sm'
              variant='outline'
              onClick={() => {
                clear()
                setFixed(original.map((v) => v * 100))
              }}
            >
              {t('Load survey shares')}
            </Button>
          )}
          <Button
            size='sm'
            variant='secondary'
            onClick={() => {
              clear()
              setFixed(fixed ? undefined : accounts.map(() => 0))
            }}
          >
            {fixed ? t('Automatic') : t('Fixed shares')}
          </Button>
          <Button
            size='sm'
            disabled={run.isPending || mismatch || !valid}
            onClick={() => run.mutate()}
          >
            {t('Run simulation')}
          </Button>
        </div>
        {mismatch && (
          <p className='text-destructive text-sm'>
            {t('Shares must add up to 100%.')}
          </p>
        )}
        {run.isError && (
          <Alert variant='destructive'>
            <AlertDescription>
              {getServerErrorMessage(run.error, t('No feasible mix'))}
            </AlertDescription>
          </Alert>
        )}
      </Block>
      <Block
        title={t('Comparison')}
        description={t(
          'Survey answers are preferences. The calibrated mix also applies risk limits.'
        )}
        actions={data && <State value={data.decision} />}
      >
        <StaticDataTable
          data={accounts}
          getRowKey={(r) => r.id}
          columns={[
            { id: 'id', header: t('Channel'), cell: (a) => a.id },
            {
              id: 'survey',
              header: t('Survey'),
              cell: (_, i) =>
                pct(original && originalApplies ? original[i] * 100 : null),
            },
            {
              id: 'auto',
              header: t('Automatic'),
              cell: (_, i) =>
                pct(data?.auto ? 100 * data.auto.shares[i] : null),
            },
            {
              id: 'actual',
              header: t('First placements'),
              cell: (_, i) => number(data?.counts[i]),
            },
          ]}
        />
        {!data && (
          <p className='text-muted-foreground text-sm'>
            {t(
              'Run a simulation to see the recommended mix and customer exposure.'
            )}
          </p>
        )}
        {data && (
          <>
            {accounts.map((a, i) => (
              <div key={a.id} className='flex flex-col gap-1.5 text-sm'>
                <div className='flex justify-between'>
                  <span>{a.id}</span>
                  <b>{pct((100 * data.counts[i]) / (users * sessions))}</b>
                </div>
                <Progress
                  aria-label={a.id}
                  value={(100 * data.counts[i]) / (users * sessions)}
                />
              </div>
            ))}
            <dl className='grid grid-cols-2 gap-3 border-t pt-4'>
              {[
                [t('Quality'), pct(result?.metrics.q)],
                [t('Cache'), pct(result?.metrics.cache)],
                [t('Complete delivery'), pct(result?.metrics.full)],
                [t('Unit cost'), result ? result.metrics.cost.toFixed(6) : '—'],
                [
                  t('Estimated unit profit'),
                  data.unit_margin?.toFixed(6) ?? '—',
                ],
                [t('Worst exposure'), pct(data.worst_exposure_pct)],
                [t('Above limit'), number(data.over_limit_users)],
                [t('Exposure cap exceeded'), number(data.overrides)],
                [t('Required cache on new input'), pct(result?.required_pct)],
                [t('Projected cache'), pct(result?.projected)],
              ].map(([label, val]) => (
                <div key={label}>
                  <dt className='text-muted-foreground text-xs'>{label}</dt>
                  <dd className='text-lg font-medium tabular-nums'>{val}</dd>
                </div>
              ))}
            </dl>
            {result?.alerts.map((a) => (
              <State key={a} value={a} />
            ))}
          </>
        )}
      </Block>
    </div>
  )
}
