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
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { HtmlPreview } from '../components/html-preview'
import { quarantinePreviewDocument } from '../lib/preview'
import { formatQuarantineTime } from '../lib/time'

afterEach(cleanup)

it('preserves SVG IDs, internal reuse, gradients and CSS animation in restricted previews', () => {
  const html = '<html><head><style>#bike{animation:ride 2s infinite}@keyframes ride{to{transform:translateX(40px)}}</style></head><body><svg xmlns="http://www.w3.org/2000/svg"><defs><linearGradient id="paint"><stop offset="0" stop-color="red"/></linearGradient><g id="wheel"><circle r="10"/></g></defs><g id="bike" fill="url(#paint)"><use href="#wheel"/><animateTransform attributeName="transform" type="rotate" from="0" to="360" dur="1s" repeatCount="indefinite"/></g></svg></body></html>'
  const parsed = new DOMParser().parseFromString(quarantinePreviewDocument(html), 'text/html')
  expect(parsed.querySelector('#bike')).not.toBeNull()
  expect(parsed.querySelector('use')?.getAttribute('href')).toBe('#wheel')
  expect(parsed.querySelector('#bike')?.getAttribute('fill')).toBe('url(#paint)')
  expect(parsed.head.textContent).toContain('#bike{animation:ride')
  expect(parsed.querySelector('animateTransform')?.getAttribute('dur')).toBe('1s')
})

it('removes executable output, redirects, forms and external SVG references before rendering', () => {
  const html = '<html><head><meta http-equiv="refresh" content="0;url=https://bad.test"><base href="https://bad.test"></head><body onload="alert(1)"><script>location="https://bad.test"</script><iframe src="https://bad.test"></iframe><a href="https://bad.test">link</a><form action="https://bad.test"><input name="x"></form><img src="https://bad.test/a"><svg><use href="https://bad.test/x.svg#bike"/><g id="safe"/><animate href="#safe" attributeName="href" values="https://bad.test/x"/><foreignObject><div>external</div></foreignObject></svg></body></html>'
  const parsed = new DOMParser().parseFromString(quarantinePreviewDocument(html), 'text/html')
  expect(parsed.querySelector('script,iframe,base,form,a,foreignObject')).toBeNull()
  expect(parsed.querySelector('[onload],[href^="http"],[src^="http"]')).toBeNull()
  expect(parsed.querySelector('animate')).toBeNull()
  expect(parsed.querySelector('meta[http-equiv="refresh"]')).toBeNull()
  expect(parsed.head.firstElementChild?.getAttribute('http-equiv')).toBe('Content-Security-Policy')
  expect(parsed.head.firstElementChild?.getAttribute('content')).toContain("script-src 'none'")
  expect(parsed.head.firstElementChild?.getAttribute('content')).toContain("connect-src 'none'")
})

it('renders previews in a script-free opaque sandbox without admin document injection', () => {
  render(<HtmlPreview html='<p>Result</p><script>alert(1)</script>' title='Review preview' />)
  const frame = screen.getByTitle('Review preview')
  expect(frame).toHaveAttribute('sandbox', '')
  expect(frame).toHaveAttribute('referrerpolicy', 'no-referrer')
  expect(frame).toHaveAttribute('loading', 'lazy')
  expect(frame.getAttribute('srcdoc')).not.toContain('<script>')
  expect(document.querySelector('p')).toBeNull()
})

it('uses Beijing time and normalizes the supported Chinese language aliases', () => {
  const timestamp = Date.UTC(2026, 10, 3, 0, 0, 0) / 1000
  expect(formatQuarantineTime(timestamp, 'zhCN')).toContain('08:00:00')
  expect(formatQuarantineTime(timestamp, 'zhTW')).toContain('08:00:00')
  expect(formatQuarantineTime(0, 'zh')).toBe('—')
})
