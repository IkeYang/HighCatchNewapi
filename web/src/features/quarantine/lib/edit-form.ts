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
import type { TFunction } from 'i18next'
import { z } from 'zod'

import type { QuarantineEditConfig, QuarantineEditInput } from '../types'
import { quarantineFormSchema } from './form'

function hasControlCharacters(value: string): boolean {
  return [...value].some(
    (character) =>
      character.charCodeAt(0) < 32 || character.charCodeAt(0) === 127
  )
}

function modelNames(value: string): string[] {
  return [
    ...new Set(
      value
        .split(/[,\r\n]+/)
        .map((item) => item.trim())
        .filter(Boolean)
    ),
  ]
}

function modelMapping(value: string): Record<string, string> | null {
  try {
    const parsed: unknown = JSON.parse(value.trim() || '{}')
    if (
      parsed === null ||
      typeof parsed !== 'object' ||
      Array.isArray(parsed)
    ) {
      return null
    }
    if (
      !Object.entries(parsed).every(
        ([key, item]) =>
          key.trim() !== '' &&
          key.length <= 255 &&
          typeof item === 'string' &&
          item.trim() !== '' &&
          item.length <= 255
      )
    ) {
      return null
    }
    return parsed as Record<string, string>
  } catch {
    return null
  }
}

export function quarantineEditSchema(
  t: TFunction,
  kind: QuarantineEditConfig['credential_kind'],
  allowUnknownRate = false
) {
  const original = quarantineFormSchema(t)
  const integer = (min: number, max: number) =>
    z
      .string()
      .refine(
        (value) =>
          value.trim() !== '' &&
          Number.isSafeInteger(Number(value)) &&
          Number(value) >= min &&
          Number(value) <= max,
        t('Enter an integer within the allowed range')
      )
  return z
    .object({
      name: original.shape.name,
      base_url: original.shape.base_url,
      groups: original.shape.groups,
      multiplier: z
        .string()
        .refine(
          (value) =>
            value.trim() !== '' &&
            Number.isFinite(Number(value)) &&
            Number(value) <= 100 &&
            (Number(value) > 0 || (allowUnknownRate && Number(value) === 0)),
          t('Rate must be greater than zero and at most 100')
        ),
      protocol: original.shape.protocol,
      models_text: z
        .string()
        .max(65536)
        .refine(
          (value) =>
            modelNames(value).length <= 4096 &&
            modelNames(value).every(
              (name) => name.length <= 255 && !hasControlCharacters(name)
            ),
          t('Enter one or more valid model names')
        ),
      mapping_text: z
        .string()
        .max(65536)
        .refine(
          (value) => modelMapping(value) !== null,
          t('Enter a JSON object mapping model names to model names')
        ),
      max_concurrency: integer(0, 1000000),
      priority: integer(-1000000, 1000000),
      weight: integer(0, 1000000),
      key: z
        .string()
        .max(65536)
        .refine((value) => {
          if (!value.trim()) return true
          if (kind === 'unsupported') return false
          if (kind === 'api_key') {
            return !hasControlCharacters(value) && value.trim().length <= 8192
          }
          try {
            const parsed: unknown = JSON.parse(value)
            if (
              !parsed ||
              typeof parsed !== 'object' ||
              Array.isArray(parsed)
            ) {
              return false
            }
            const key = parsed as Record<string, unknown>
            const account = key.account_id ?? key.chatgpt_account_id
            return (
              typeof key.access_token === 'string' &&
              key.access_token.trim() !== '' &&
              typeof account === 'string' &&
              account.trim() !== ''
            )
          } catch {
            return false
          }
        }, t('Enter valid replacement credentials or leave blank to keep the existing credentials')),
      proxy_enabled: z.boolean(),
      proxy_protocol: z.enum(['http', 'https', 'socks5', 'socks5h']),
      proxy_host: z.string().trim().max(253),
      proxy_port: z.string(),
      proxy_username: z.string().max(512),
      proxy_password: z.string().max(4096),
    })
    .superRefine((value, context) => {
      if (!value.proxy_enabled) return
      if (
        !value.proxy_host ||
        /[\s/?#@]/.test(value.proxy_host) ||
        value.proxy_host.includes('://')
      ) {
        context.addIssue({
          code: 'custom',
          path: ['proxy_host'],
          message: t('Enter a proxy hostname or IP address without a URL'),
        })
      }
      const port = Number(value.proxy_port)
      if (!Number.isInteger(port) || port < 1 || port > 65535) {
        context.addIssue({
          code: 'custom',
          path: ['proxy_port'],
          message: t('Enter a port between 1 and 65535'),
        })
      }
    })
}

export type QuarantineEditFormValues = z.infer<
  ReturnType<typeof quarantineEditSchema>
>

export function quarantineEditDefaults(
  config: QuarantineEditConfig
): QuarantineEditFormValues {
  return {
    name: config.name,
    base_url: config.base_url,
    groups: config.groups,
    multiplier: String(config.multiplier),
    protocol: config.protocol,
    models_text: config.models.join(', '),
    mapping_text: JSON.stringify(config.model_mapping ?? {}, null, 2),
    max_concurrency: String(config.max_concurrency),
    priority: String(config.priority),
    weight: String(config.weight),
    key: '',
    proxy_enabled: config.proxy.enabled,
    proxy_protocol: config.proxy.protocol || 'http',
    proxy_host: config.proxy.host,
    proxy_port: String(config.proxy.port || 443),
    proxy_username: config.proxy.username,
    proxy_password: '',
  }
}

export function quarantineEditPayload(
  config: QuarantineEditConfig,
  values: QuarantineEditFormValues
): QuarantineEditInput {
  const payload: QuarantineEditInput = {
    revision: config.revision,
    name: values.name,
    base_url: values.base_url,
    groups: values.groups,
    multiplier: Number(values.multiplier),
    protocol: values.protocol,
    models: modelNames(values.models_text),
    model_mapping: modelMapping(values.mapping_text) ?? {},
    max_concurrency: Number(values.max_concurrency),
    priority: Number(values.priority),
    weight: Number(values.weight),
    proxy: {
      enabled: values.proxy_enabled,
      protocol: values.proxy_protocol,
      host: values.proxy_host,
      port: Number(values.proxy_port) || 443,
      username: values.proxy_username,
    },
  }
  if (values.key.trim()) payload.key = values.key.trim()
  if (config.multiplier === 0 && Number(values.multiplier) === 0) {
    delete payload.multiplier
  }
  if (values.proxy_enabled && values.proxy_password && payload.proxy) {
    payload.proxy.password = values.proxy_password
  }
  return payload
}
