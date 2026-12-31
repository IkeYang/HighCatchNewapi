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

import { Switch } from '@/components/ui/switch'

import { Numeric } from '../pools/Fields'
import type { PoolId, Rules } from '../pools/types'

export function RuleEditor(props: {
  id: PoolId
  value: Rules
  edit: (r: Rules) => void
}) {
  const { t } = useTranslation()
  const { thresholds, weights, limits } = props.value
  const goal = (k: keyof Rules['thresholds'], label: string, max = 100) => (
    <Numeric
      max={max}
      label={label}
      value={thresholds[k]}
      onChange={(v) =>
        props.edit({ ...props.value, thresholds: { ...thresholds, [k]: v } })
      }
    />
  )
  const weight = (k: keyof Rules['weights'], label: string) => (
    <Numeric
      step={k === 'risk_lambda' ? 0.0001 : 0.01}
      max={k === 'risk_lambda' ? 1 : 5}
      label={label}
      value={weights[k]}
      onChange={(v) =>
        props.edit({ ...props.value, weights: { ...weights, [k]: v } })
      }
    />
  )
  function limit(change: Partial<Rules['limits']>) {
    props.edit({ ...props.value, limits: { ...limits, ...change } })
  }
  return (
    <div className='grid gap-3 sm:grid-cols-2 xl:grid-cols-4'>
      {goal('q_pct', t('Quality target (%)'))}
      {goal('cache_pct', t('Cache floor (%)'))}
      {goal('cache_ideal_pct', t('Ideal cache (%)'))}
      {goal('first_pct', t('First attempt (%)'))}
      {goal('final_pct', t('Complete delivery (%)'))}
      {props.id === 'R' && (
        <>
          {goal('buffer_pp', t('Normal buffer (pp)'), 20)}
          {goal('failure_buffer_pp', t('Recovery buffer (pp)'), 20)}
        </>
      )}
      {weight('quality', t('Quality weight'))}
      {weight('cost', t('Cost weight'))}
      {weight('cache', t('Cache weight'))}
      {weight('risk_lambda', t('Risk penalty'))}
      <Numeric
        label={t('New channel cap (%)')}
        value={limits.new_pct}
        onChange={(new_pct) => limit({ new_pct })}
      />
      {props.id === 'F' && (
        <Numeric
          label={t('Quality hold cap (%)')}
          value={limits.bad_pct}
          onChange={(bad_pct) => limit({ bad_pct })}
        />
      )}
      <Numeric
        max={100}
        label={t('Reserve (%)')}
        value={props.value.reserve_bp / 100}
        onChange={(v) =>
          props.edit({ ...props.value, reserve_bp: Math.round(v * 100) })
        }
      />
      {props.id === 'K' && (
        <>
          {limits.cumulative_pct.map((value, index) => (
            <Numeric
              key={[95, 97, 98, 99][index]}
              label={
                `${t('Cumulative cap')} ` +
                `<${[95, 97, 98, 99][index]}` +
                ` (%)`
              }
              value={value}
              onChange={(v) =>
                limit({
                  cumulative_pct: limits.cumulative_pct.map((old, i) =>
                    i === index ? v : old
                  ),
                })
              }
            />
          ))}
          <label className='flex items-center gap-2 text-sm'>
            <Switch
              checked={limits.avoid_consecutive_weak}
              onCheckedChange={(avoid_consecutive_weak) =>
                limit({ avoid_consecutive_weak })
              }
            />
            {t('Avoid consecutive weak channels')}
          </label>
        </>
      )}
    </div>
  )
}
