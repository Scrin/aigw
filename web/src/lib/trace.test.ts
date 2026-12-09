import { describe, expect, it } from 'vitest'
import { fixtures } from '../test/fixtures'
import { traceLink } from './trace'

describe('trace links', () => {
  const done = fixtures.snapshot.recent.find((v) => v.phase === 'done')!

  it('fills in the template', () => {
    const link = traceLink('https://grafana.example.com/t/{trace_id}?from={start_ms}&to={end_ms}', done, 0)
    expect(link).toBe(
      `https://grafana.example.com/t/${done.trace_id}?from=${Date.parse(done.arrived)}&to=${Date.parse(done.ended!)}`,
    )
  })

  it("makes none without a template or a trace that wasn't recorded", () => {
    expect(traceLink(undefined, done, 0)).toBeUndefined()
    expect(traceLink('https://grafana.example.com/{trace_id}', { ...done, trace_id: undefined }, 0)).toBeUndefined()
  })

  it('ends a request in flight now', () => {
    const running = fixtures.requests.upsert[0]!
    expect(traceLink('https://x.example.com/{trace_id}/{end_ms}', running, 1234)).toMatch(/\/1234$/)
  })
})
