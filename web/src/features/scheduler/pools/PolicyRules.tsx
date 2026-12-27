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

import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from '@/components/ui/accordion'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'

import { Block, Numeric, Pick } from './Fields'
import { usePoolText } from './labels'
import type { Panel, Policy } from './types'

export function PolicyRules(
  props: Panel & { policy: Policy; update: (p: Partial<Policy>) => void }
) {
  const { t } = useTranslation()
  const { word, pools } = usePoolText()
  const p = props.policy
  const id = props.pool.pool_id
  const locked = p.inherit || !props.canOperate
  const goals = p.thresholds
  const limits = p.limits
  const goal = (key: keyof Policy['thresholds'], label: string, max = 100) => (
    <Numeric
      label={label}
      max={max}
      disabled={locked}
      value={goals[key]}
      onChange={(v) => props.update({ thresholds: { ...goals, [key]: v } })}
    />
  )
  const weights = (key: keyof Policy['weights'], label: string) => (
    <Numeric
      disabled={locked}
      label={label}
      step={key === 'risk_lambda' ? 0.0001 : 0.01}
      max={key === 'risk_lambda' ? 1 : 5}
      value={p.weights[key]}
      onChange={(v) => props.update({ weights: { ...p.weights, [key]: v } })}
    />
  )
  return (
    <Block
      title={t('Routing policy')}
      description={p.inherit ? t('Using pool defaults') : t('Model override')}
      actions={
        <Field orientation='horizontal' className='w-fit'>
          <Switch
            id='inherit'
            checked={p.inherit}
            disabled={!props.canOperate}
            onCheckedChange={(v) =>
              props.update(
                v
                  ? { ...props.pool.defaults, inherit: true }
                  : { inherit: false }
              )
            }
          />
          <FieldLabel htmlFor='inherit'>{t('Use pool defaults')}</FieldLabel>
        </Field>
      }
    >
      <div className='grid gap-4 sm:grid-cols-2 xl:grid-cols-4'>
        <Pick
          disabled={!props.canOperate}
          label={t('Allocation method')}
          value={p.strategy}
          items={['auto', 'fixed', 'native'].map((v) => ({
            value: v,
            label: word(v),
          }))}
          onChange={(v) => {
            if (v === 'auto' || v === 'fixed' || v === 'native') {
              props.update({ strategy: v })
            }
          }}
        />
        {goal('q_pct', t('Quality target (%)'))}
        {goal('cache_pct', t('Cache floor (%)'))}
        {id === 'R'
          ? goal('buffer_pp', t('Normal buffer (pp)'), 20)
          : goal('cache_ideal_pct', t('Ideal cache (%)'))}
      </div>
      {id === 'F' && (
        <p className='text-muted-foreground text-xs'>
          {t('Cache above 90% still earns additional weight.')}
        </p>
      )}
      <Accordion>
        <AccordionItem value='advanced'>
          <AccordionTrigger>
            {t('Advanced safeguards and billing units')}
          </AccordionTrigger>
          <AccordionContent>
            <div className='grid gap-3 px-1 py-2 sm:grid-cols-3 xl:grid-cols-4'>
              {goal('first_pct', t('First attempt (%)'))}
              {goal('final_pct', t('Complete delivery (%)'))}
              {id === 'R' &&
                goal('failure_buffer_pp', t('Recovery buffer (pp)'), 20)}
              <Numeric
                disabled={locked}
                label={t('New channel cap (%)')}
                value={limits.new_pct}
                onChange={(v) =>
                  props.update({ limits: { ...limits, new_pct: v } })
                }
              />
              {id === 'F' && (
                <Numeric
                  disabled={locked}
                  label={t('Quality hold cap (%)')}
                  value={limits.bad_pct}
                  onChange={(v) =>
                    props.update({ limits: { ...limits, bad_pct: v } })
                  }
                />
              )}
              <Numeric
                label={t('Margin reserve (%)')}
                disabled={locked}
                value={p.reserve_bp / 100}
                onChange={(v) =>
                  props.update({ reserve_bp: Math.round(v * 100) })
                }
              />
              {id !== 'R' && (
                <>
                  {weights('cost', t('Cost weight'))}
                  {weights('quality', t('Quality weight'))}
                  {weights('cache', t('Cache weight'))}
                  {weights('risk_lambda', t('Risk penalty'))}
                </>
              )}
              {id === 'K' && (
                <>
                  {limits.cumulative_pct.map((v, i) => (
                    <Numeric
                      key={[95, 97, 98, 99][i]}
                      label={t('Below {{level}}% · cap (%)', {
                        level: [95, 97, 98, 99][i],
                      })}
                      value={v}
                      disabled={locked}
                      onChange={(cap) =>
                        props.update({
                          limits: {
                            ...limits,
                            cumulative_pct: limits.cumulative_pct.map((x, n) =>
                              n === i ? cap : x
                            ),
                          },
                        })
                      }
                    />
                  ))}
                  <Field orientation='horizontal' className='col-span-full'>
                    <Switch
                      id='avoid'
                      disabled={locked}
                      checked={limits.avoid_consecutive_weak}
                      onCheckedChange={(v) =>
                        props.update({
                          limits: { ...limits, avoid_consecutive_weak: v },
                        })
                      }
                    />
                    <FieldLabel htmlFor='avoid'>
                      {t('Avoid consecutive assignments below 99%')}
                    </FieldLabel>
                  </Field>
                </>
              )}
              <Field>
                <FieldLabel htmlFor='tariff'>{t('Tariff ID')}</FieldLabel>
                <Input
                  disabled={!props.canOperate}
                  id='tariff'
                  value={p.tariff_id}
                  onChange={(e) => props.update({ tariff_id: e.target.value })}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor='unit'>{t('Business unit')}</FieldLabel>
                <Input
                  disabled={!props.canOperate}
                  id='unit'
                  value={p.unit_id}
                  onChange={(e) => props.update({ unit_id: e.target.value })}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor='currency'>{t('Currency')}</FieldLabel>
                <Input
                  id='currency'
                  value={p.currency}
                  maxLength={3}
                  disabled={!props.canOperate}
                  onChange={(e) =>
                    props.update({ currency: e.target.value.toUpperCase() })
                  }
                />
              </Field>
              <Numeric
                label={t('Micros per score unit')}
                min={1}
                max={9e15}
                step={1}
                value={p.score_scale_micros}
                disabled={!props.canOperate}
                onChange={(v) => props.update({ score_scale_micros: v })}
              />
            </div>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={!props.sensitive || locked}
              onClick={() =>
                props.confirm({
                  sensitive: true,
                  title: t('Set pool defaults'),
                  detail: `${pools[id]} · ${t(
                    'Affects every model using pool defaults.'
                  )}`,
                  url: `/pools/${id}/defaults`,
                  body: {
                    base_version: props.pool.version,
                    thresholds: goals,
                    weights: p.weights,
                    limits,
                    reserve_bp: p.reserve_bp,
                  },
                })
              }
            >
              {t('Set pool defaults')}
            </Button>
          </AccordionContent>
        </AccordionItem>
      </Accordion>
    </Block>
  )
}
