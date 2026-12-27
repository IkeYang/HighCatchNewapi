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
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Check, RefreshCw, RotateCcw } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'

import { read } from '../pools/api'
import { ConfirmChange } from '../pools/ConfirmChange'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Action, Pool } from '../pools/types'
import { useAllocation, type Allocation, type Profile } from './allocation'
import { AllocationTable } from './AllocationTable'
import { Distribution } from './Distribution'
import { ProfileCards } from './ProfileCards'

type DeskProps = {
  pool: Pool
  userId: number
  model: string
  onModel: (name: string) => void
  onQuality?: (name: string) => void
  sensitive: boolean
  refresh: () => void
}

export function AllocationDesk(props: DeskProps) {
  const { t } = useTranslation()
  const { word } = usePoolText()
  const { names } = useAllocation()
  const [window, setWindow] = useState('60m')
  const group = props.pool
  const candidates = Object.keys(group.models)
    .filter((k) => group.models[k].current?.strategy === 'auto')
    .sort()
  const initial = candidates.includes('gpt-6-astra')
    ? 'gpt-6-astra'
    : (candidates[0] ?? '')
  const model = candidates.includes(props.model) ? props.model : initial
  const path = `/pools/${group.pool_id}`
  const query = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      group.pool_id,
      'allocation',
      model,
      window,
      group.version,
    ],
    queryFn: ({ signal }) =>
      read<Allocation>(
        `${path}/allocation?model=${encodeURIComponent(model)}&window=${
          window
        }`,
        signal
      ),
    enabled: Boolean(model && group.binding),
    retry: false,
    refetchInterval: (q) => (q.state.data?.updating ? 2500 : 30000),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: false,
    meta: { errorToast: false },
  })
  function refresh() {
    props.refresh()
    void query.refetch()
  }
  if (!group.binding || !model) {
    return (
      <Alert>
        <AlertDescription>
          {t(
            'Bind a group and publish an automatic policy to compare strategies.'
          )}
        </AlertDescription>
      </Alert>
    )
  }
  const data = query.data
  const options = [
    { value: '15m', label: t('Last 15 minutes') },
    { value: '60m', label: t('Last hour') },
    { value: '24h', label: t('Last 24 hours') },
  ]
  return (
    <div className='flex min-w-0 flex-col gap-4'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          <div className='min-w-44'>
            <Pick
              label={t('Model')}
              compact
              items={candidates.map((k) => ({ label: k, value: k }))}
              value={model}
              onChange={props.onModel}
            />
          </div>
          {data && (
            <>
              <Badge
                variant={
                  data.effective_mode === 'active' ? 'default' : 'secondary'
                }
              >
                V7 · {word(data.effective_mode)}
              </Badge>
              <span>
                {t('Configured')} · <b>{names[data.selected]}</b>
              </span>
              <span className='text-muted-foreground'>
                {data.overridden
                  ? t('Custom model strategy')
                  : t('Pool default strategy')}
              </span>
            </>
          )}
        </div>
        <div className='flex max-w-full flex-wrap items-center gap-2'>
          {props.onQuality && (
            <Button
              size='sm'
              variant='outline'
              onClick={() => props.onQuality?.(model)}
            >
              {t('Intelligence history and tuning')}
            </Button>
          )}
          <Pick
            label={t('Time range')}
            compact
            items={options}
            value={window}
            onChange={setWindow}
          />
          <Button
            variant='outline'
            size='icon'
            onClick={refresh}
            aria-label={t('Refresh')}
            disabled={query.isFetching}
          >
            <RefreshCw aria-hidden='true' />
          </Button>
        </div>
      </div>
      {query.isError && (
        <ErrorState title={t('Failed to load scheduler')} onRetry={refresh} />
      )}
      {!data && query.isPending && (
        <LoadingState message={t('Loading scheduler...')} />
      )}
      {data && (
        <Compare
          key={`${data.pool_id}-${model}-${data.version}`}
          data={data}
          pool={group}
          disabled={
            query.isError ||
            !group.leader ||
            !group.ledger_ready ||
            !group.token_valid ||
            data.version !== group.version
          }
          canWrite={props.sensitive}
          refresh={refresh}
        />
      )}
    </div>
  )
}

export function Compare(props: {
  data: Allocation
  pool: Pool
  disabled: boolean
  canWrite: boolean
  refresh: () => void
}) {
  const { data, pool } = props
  const { t } = useTranslation()
  const { number } = usePoolText()
  const { names } = useAllocation()
  const [selected, pick] = useState<Profile>(data.selected)
  const [scope, setScope] = useState('model')
  const [action, setAction] = useState<Action>()
  const choice = data.profiles.find((x) => x.name === selected)
  if (!choice) return null
  const group = scope === 'group'
  const configured = group ? data.default_profile : data.selected
  const digest = group ? data.group_digest : data.model_digest
  const disabled = props.disabled || !digest || Boolean(action)
  const changed = selected !== configured
  const stopping = selected === 'original'
  function apply(inherit = false) {
    const type = inherit ? 'inherit' : selected
    const target = group ? '*' : data.model
    const title = inherit ? t('Follow group default') : t('Apply strategy')
    const scopeText = group
      ? `${t('Pool default strategy')} · ${number(data.group_scope)} ${t('Models')}`
      : data.model
    const next = inherit ? data.default_profile : selected
    const real = group ? data.live_scope > 0 : data.effective_mode === 'active'
    const detail = [
      data.pool_id,
      scopeText,
      `${names[configured]} → ${names[next]}`,
      real
        ? t('This changes future live first picks.')
        : t('The existing routing mode will stay unchanged.'),
      group ? t('Explicit model overrides are kept.') : '',
    ]
      .filter(Boolean)
      .join(' · ')
    setAction({
      title,
      detail,
      method: 'put',
      sensitive: true,
      danger: real,
      defaultReason: title,
      url: `/pools/${data.pool_id}/profile`,
      body: {
        model: target,
        profile: type,
        base_version: data.version,
        input_digest: digest,
      },
      onSuccess: props.refresh,
    })
  }
  return (
    <>
      <ProfileCards
        data={data}
        selected={selected}
        pick={pick}
        disabled={Boolean(action)}
      />
      <div className='bg-muted/40 flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-xl border p-3'>
        <div className='flex max-w-full flex-wrap items-center gap-2'>
          <Badge variant='outline'>
            {selected === data.selected ? t('Current target') : t('Preview')} ·{' '}
            {names[selected]}
          </Badge>
          {!stopping && (
            <Button
              size='sm'
              variant='ghost'
              disabled={Boolean(action)}
              onClick={() => pick('original')}
            >
              <RotateCcw />
              {t('Original calculation')}
            </Button>
          )}
          <Button
            size='sm'
            variant='ghost'
            render={
              <Link
                to='/scheduler'
                search={{
                  view: 'pools',
                  pool: data.pool_id,
                  model: data.model,
                  tab: 'history',
                }}
              />
            }
          >
            {t('Decisions and versions')}
          </Button>
        </div>
        {props.canWrite && (
          <div className='flex max-w-full flex-wrap items-center gap-2'>
            <Pick
              compact
              label={t('Apply to')}
              value={scope}
              disabled={Boolean(action)}
              onChange={setScope}
              items={[
                { value: 'model', label: t('This model') },
                {
                  value: 'group',
                  label: `${t('Pool default strategy')} · ${number(data.group_scope)}`,
                },
              ]}
            />
            {!group && data.overridden && (
              <Button
                size='sm'
                variant='outline'
                disabled={disabled}
                onClick={() => apply(true)}
              >
                {t('Follow group default')}
              </Button>
            )}
            <Button
              size='sm'
              disabled={disabled || !changed || (group && data.overridden)}
              onClick={() => apply()}
            >
              <Check />
              {t('Apply strategy')}
            </Button>
          </div>
        )}
        {group && (
          <p className='text-muted-foreground w-full text-xs'>
            {t('Explicit model overrides are kept.')}{' '}
            {data.overridden
              ? t('This model has an override. Follow the group default first.')
              : `${t('Live models affected')} · ${number(data.live_scope)}`}
          </p>
        )}
      </div>
      {data.plan?.status === 'target_shortfall' && (
        <Alert>
          <AlertDescription>
            {t(
              'The current mix falls short of a target. Service remains available.'
            )}
          </AlertDescription>
        </Alert>
      )}
      <Distribution data={data} choice={choice} pool={pool} />
      <AllocationTable data={data} choice={choice} pool={pool} />
      {action && (
        <ConfirmChange
          action={action}
          allowed={!props.disabled && digest === action.body.input_digest}
          close={() => setAction(undefined)}
        />
      )}
    </>
  )
}
