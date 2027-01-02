import { useQuery } from '@tanstack/react-query'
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
import { ChartColumn, Download } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { downloadCsv, toCsvLine } from '@/lib/csv'

import { preview } from '../pools/api'
import { usePoolText } from '../pools/labels'
import type { Policy, Replay, Snapshot, TrialRules } from '../quality/types'
import { ScoreMeter } from './ScoreMeter'
import { summarizeVariant } from './statistics'
import type { Profile } from './types'

type Variant = {
  profile: Profile
  policy: Policy
  label: string
  constraints?: TrialRules
}
type Props = {
  path: string
  snapshot: Snapshot
  focus: string
  ready: boolean
  variants: Variant[]
}
type Stats = ReturnType<typeof summarizeVariant> & {
  label: string
  profile?: Profile
  policy?: Policy
  constraints?: TrialRules
}
export function Compare({ path, snapshot, focus, ready, variants }: Props) {
  const { t } = useTranslation()
  const { number, rate } = usePoolText()
  const query = useQuery({
    queryKey: [
      'scheduler',
      'frozen-variants',
      snapshot.data_id,
      focus,
      variants,
    ],
    enabled: false,
    retry: false,
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const data: Stats[] = []
      for (const [index, variant] of variants.entries()) {
        const seq = 100 + index
        const result = await preview<Replay>(
          `${path}/replay`,
          {
            data_id: snapshot.data_id,
            base_version: snapshot.version,
            seq,
            profile: variant.profile,
            policy: variant.policy,
            ...variant.constraints,
          },
          signal
        )
        if (result.data_id !== snapshot.data_id || result.seq !== seq) {
          throw new Error('stale_snapshot')
        }
        if (index === 0) {
          data.push({
            label: t('Current group replay'),
            ...summarizeVariant(result.rows, focus, snapshot.to_ms, false),
          })
        }
        data.push({
          ...variant,
          ...summarizeVariant(result.rows, focus, snapshot.to_ms, true),
        })
      }
      return data
    },
    meta: { errorToast: false },
  })
  const columns: StaticDataTableColumn<Stats>[] = [
    { id: 'option', header: t('Strategy'), cell: (s) => s.label },
    { id: 'verified', header: t('Valid dual results'), cell: (s) => s.samples },
    { id: 'count', header: t('Pause entries'), cell: (s) => s.stops },
    {
      id: 'duration',
      header: t('Paused account minutes'),
      cell: (s) => number(s.minutes),
    },
    {
      id: 'mean',
      header: t('Time-weighted H'),
      cell: (s) => (
        <ScoreMeter value={s.mean} tone='weight' label={t('Time-weighted H')} />
      ),
    },
    { id: 'price', header: t('Target cost rate'), cell: (s) => rate(s.rate) },
    {
      id: 'cache',
      header: t('Target cache'),
      cell: (s) => (
        <ScoreMeter value={s.cache} percent label={t('Target cache')} />
      ),
    },
  ]
  function exportResults() {
    if (!query.data) return
    const params = Object.keys(variants[0].policy) as (keyof Policy)[]
    const header = [
      'variant',
      'snapshot_version',
      'from_ms',
      'to_ms',
      'samples',
      'stops',
      'minutes',
      'mean_h',
      'cost_rate',
      'cache_pct',
      'profile',
      ...params,
      'rules_scope',
      'rules_json',
    ]
    const rows = query.data.map((r, i) =>
      toCsvLine(
        [
          ['historical', 'conservative', 'balanced', 'aggressive', 'candidate'][
            i
          ],
          snapshot.version,
          snapshot.from_ms,
          snapshot.to_ms,
          r.samples,
          r.stops,
          r.minutes,
          r.mean,
          r.rate,
          r.cache,
          r.profile,
          ...params.map((key) => r.policy?.[key]),
          r.constraints?.rules_scope,
          r.constraints && JSON.stringify(r.constraints.rules),
        ].map((v) => (v == null ? '' : String(v)))
      )
    )
    downloadCsv(`v7-compare-${snapshot.from_ms}.csv`, [
      toCsvLine(header),
      ...rows,
    ])
  }
  if (!snapshot.accounts.length) return null
  return (
    <div className='space-y-3'>
      <div className='flex flex-wrap items-center gap-2'>
        <Button
          variant='outline'
          className='h-auto min-h-7 max-w-full whitespace-normal'
          size='sm'
          disabled={!ready || query.isFetching}
          onClick={() => void query.refetch()}
        >
          <ChartColumn aria-hidden />
          {query.isFetching
            ? t('Calculating...')
            : t('Compare four variants on this snapshot')}
        </Button>
        {query.data && (
          <Button
            variant='ghost'
            className='h-auto min-h-7 max-w-full whitespace-normal'
            size='sm'
            onClick={exportResults}
          >
            <Download aria-hidden />
            {t('Export parameters and comparison')}
          </Button>
        )}
        {query.isError && (
          <span role='alert' className='text-destructive text-xs'>
            {t('Refresh preview')}
          </span>
        )}
      </div>
      {query.data && (
        <>
          <StaticDataTable
            columns={columns}
            data={query.data}
            getRowKey={(s) => s.label}
            getRowClassName={(_, i) =>
              i === variants.length ? 'bg-teal-600/10' : undefined
            }
          />
          <p className='text-muted-foreground text-xs'>
            {t(
              'Only complete feasible shares contribute to group rate and cache estimates. These are not measured savings.'
            )}
          </p>
        </>
      )}
    </div>
  )
}
