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
import createDOMPurify from 'dompurify'

export const quarantinePreviewCSP = "default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src 'none'; connect-src 'none'; frame-src 'none'; child-src 'none'; object-src 'none'; media-src 'none'; form-action 'none'; base-uri 'none'"

// A thumbnail is a restricted rendering, never a trusted admin document.
// Scripts remain disabled: opaque-origin alone still permits self-navigation.
export function quarantinePreviewDocument(html: string): string {
  const purifier = createDOMPurify(window)
  purifier.addHook('uponSanitizeAttribute', (node, attribute) => {
    if (attribute.attrName === 'href' || attribute.attrName === 'xlink:href') {
      attribute.keepAttr = node.namespaceURI === 'http://www.w3.org/2000/svg' && node.nodeName.toLowerCase() !== 'a' && /^#[^\s]+$/.test(attribute.attrValue)
    }
    if (attribute.attrName === 'src') attribute.keepAttr = /^data:image\/(png|jpeg|gif|webp|avif|svg\+xml);/i.test(attribute.attrValue)
  })
  const sanitized = purifier.sanitize(html, {
    WHOLE_DOCUMENT: true,
    USE_PROFILES: { html: true, svg: true, svgFilters: true },
    ADD_TAGS: ['use', 'animate', 'animatetransform', 'animatemotion', 'mpath'],
    ADD_ATTR: ['attributename', 'attributetype', 'from', 'to', 'by', 'dur', 'repeatcount', 'repeatdur', 'begin', 'end', 'keytimes', 'keysplines', 'keypoints', 'calcmode', 'additive', 'accumulate', 'rotate', 'path'],
    FORBID_TAGS: ['script', 'iframe', 'frame', 'object', 'embed', 'link', 'meta', 'base', 'form', 'input', 'button', 'textarea', 'select', 'video', 'audio', 'source', 'track', 'a', 'foreignObject'],
    FORBID_ATTR: ['action', 'formaction', 'target', 'srcset', 'autofocus', 'ping'],
  })
  const document = new DOMParser().parseFromString(sanitized, 'text/html')
  const animationAttributes = new Set(['transform', 'opacity', 'fill', 'fill-opacity', 'stroke', 'stroke-width', 'stroke-opacity', 'stroke-dasharray', 'stroke-dashoffset', 'x', 'y', 'x1', 'y1', 'x2', 'y2', 'cx', 'cy', 'r', 'rx', 'ry', 'width', 'height', 'd', 'points', 'viewbox', 'offset', 'stop-color', 'stop-opacity'])
  for (const animation of document.querySelectorAll('animate, animateTransform')) {
    if (!animationAttributes.has((animation.getAttribute('attributeName') ?? '').toLowerCase())) animation.remove()
  }
  return `<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="${quarantinePreviewCSP}"><meta name="referrer" content="no-referrer"><meta name="viewport" content="width=device-width,initial-scale=1"><style>html,body{margin:0;min-height:100%;overflow:hidden}img,svg{max-width:100%}</style>${document.head.innerHTML}</head><body>${document.body.innerHTML}</body></html>`
}
