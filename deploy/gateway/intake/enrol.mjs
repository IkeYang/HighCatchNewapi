// DMIT1 side. A single bounded enrolment over a socket, never a web API.
// The monitoring application's own registry owns credential access. Do not
// change its schema, import its worker, or expose a credential listing API.
import { readFileSync, fstatSync, readSync, writeSync, realpathSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'
import { pathToFileURL } from 'node:url'

const sizeLimit = 16384

export function selected(query, policy) {
  if (!Number.isSafeInteger(policy.after) || policy.after < 1 ||
      !Array.isArray(policy.approved) || !Array.isArray(query) ||
      query.length < 1 || query.length > 32) throw Error('invalid selection')
  const unique = new Set()
  for (const item of query) {
    if (!item || Object.keys(item).sort().join(',') !== 'id,revision' ||
        !Number.isSafeInteger(item.id) || item.id <= 0 || unique.has(item.id) ||
        typeof item.revision !== 'string' || !/^[\w./:+@-]{1,128}$/.test(item.revision) ||
        (item.id <= policy.after && !policy.approved.some(
          entry => entry.id === item.id && entry.revision === item.revision
        ))) throw Error('outside approved scope')
    unique.add(item.id)
  }
  return query
}

export function enrol(query, policy, roster) {
  const items = []
  for (const item of selected(query, policy)) {
    const current = roster.get(item.id)
    if (!current || current.id !== item.id || current.rev !== item.revision ||
        (item.id > policy.after ? current.dynamic !== true :
          !policy.approved.some(entry => entry.id === item.id && entry.revision === item.revision &&
            typeof entry.fixed === 'boolean' && current.dynamic === !entry.fixed))) continue
    if (!Array.isArray(current.models) || typeof current.key !== 'string' ||
        current.key.length > 4096 || typeof current.base !== 'string' ||
        current.base.length > 256) continue
    items.push({id: current.id, revision: current.rev, models: current.models,
      base: current.base, key: current.key})
  }
  return items
}

async function serve() {
  if (!fstatSync(0).isSocket() || !fstatSync(1).isSocket()) throw Error('socket required')
  // stdin and stdout are duplicates of the same systemd stream socket.
  // Do not let the generic stdin stream close both halves at the request EOF.
  const buffer = Buffer.alloc(sizeLimit + 1)
  let size = 0
  for (;;) {
    const n = readSync(0, buffer, size, buffer.length - size, null)
    if (n === 0) break
    size += n
    if (size > sizeLimit) throw Error('too large')
  }
  const request = buffer.toString('utf8', 0, size)
  if (process.getuid() !== 24386 || process.getgid() !== 24386) throw Error('registry user required')
  const policy = JSON.parse(readFileSync(3))
  const query = selected(JSON.parse(request), policy)
  const seeded = query.filter(q => q.id <= policy.after &&
      policy.approved.some(entry => entry.id === q.id && entry.fixed === true))
  const fixed = seeded.length === 0 ? [] : JSON.parse(readFileSync(5)).filter(
    item => seeded.some(q => q.id === item.id && q.revision === item.rev)
  )
  const { registry } = await import('./registry.mjs')
  const db = new DatabaseSync('/run/hcv7registry/results.sqlite', {readOnly: true, timeout: 1000})
  let answer
  try {
    db.exec('PRAGMA query_only=ON')
    if (!db.prepare("SELECT 1 FROM sqlite_schema WHERE type='table' AND name='trial_channels'").get())
      throw Error('registry missing')
    const roster = registry(db, fixed, readFileSync(4))
    answer = JSON.stringify(enrol(query, policy, roster))
  } finally {
    db.close()
  }
  if (Buffer.byteLength(answer) > 192*1024) throw Error('too large')
  const raw = Buffer.from(answer)
  for (let i = 0; i < raw.length;) {
    const n = writeSync(1, raw, i, raw.length - i)
    if (!n) throw Error('short write')
    i += n
  }
  raw.fill(0)
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  serve().catch(() => { process.exitCode = 1 })
}
