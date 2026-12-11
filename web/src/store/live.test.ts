import { describe, expect, it } from 'vitest'
import type { RequestView, Slot } from '../api/types'
import { fixtures } from '../test/fixtures'
import {
  addSlots,
  applyAliases,
  applyBackends,
  applyRequests,
  applyServer,
  applySnapshot,
  applyStats,
  emptyState,
} from './live'

const now = Date.parse(fixtures.snapshot.now)

describe('the live store', () => {
  it('takes the snapshot whole', () => {
    const s = applySnapshot(emptyState, fixtures.snapshot, now)
    expect(s.connection).toBe('live')
    expect(s.seq).toBe(fixtures.snapshot.seq)
    expect(s.recent.map((v) => v.phase)).toEqual(['rejected', 'done'])
    expect(s.groups.global?.requests).toBe(1)
    expect(s.groups.models['ollama/gemma4:e2b']?.requests).toBe(1)
    expect(s.server?.trace_link).toContain('{trace_id}')
    expect(s.skew).toBe(0)
    expect(s.restartedFrom).toBeUndefined()
  })

  it('applies the events after it', () => {
    let s = applySnapshot(emptyState, fixtures.snapshot, now)
    s = applyRequests(s, fixtures.requests, now)
    expect(Object.keys(s.active)).toEqual(['3'])
    expect(s.active['3']?.phase).toBe('streaming')
    expect(s.active['3']?.chunks).toBe(2)
    s = applyStats(s, fixtures.stats, now)
    expect(s.history.global.at(-1)?.at).toBe(fixtures.stats.slots.global.at(-1)?.at)
    expect(s.history.global.at(-1)?.active).toBe(1)
    expect(s.groups.global?.active).toBe(1)
    s = applyBackends(s, fixtures.backends, now)
    expect(s.backends.find((b) => b.name === 'ollama')?.last_poll?.outcome).toBe('timeout')
    expect(s.backends.map((b) => b.name)).toEqual(['ollama', 'vllm'])
    s = applyAliases(s, fixtures.aliases, now)
    expect(s.aliases[0]?.available).toBe(false)
    expect(s.server?.store?.up).toBe(true)
    s = applyServer(s, fixtures.server, now)
    expect(s.server?.shutting_down).toBe(true)
    expect(s.server?.store?.up).toBe(false)
    expect(s.server?.store?.error).toContain('disk full')
  })

  it('moves ended requests to the recent ones, newest first, once each, up to the limit', () => {
    let s = applySnapshot(
      emptyState,
      { ...fixtures.snapshot, server: { ...fixtures.snapshot.server, recent_limit: 3 } },
      now,
    )
    const v = (id: string): RequestView => ({ ...fixtures.requests.upsert[0]!, id, phase: 'done' })
    s = applyRequests(s, { ...fixtures.requests, upsert: [v('7')], ended: [] }, now)
    s = applyRequests(s, { ...fixtures.requests, upsert: [], ended: [v('7'), v('8')] }, now)
    expect(s.active['7']).toBeUndefined()
    expect(s.recent.map((r) => r.id)).toEqual(['8', '7', '2'])
    // A request the snapshot had already, sent again in the frame after it, isn't there twice.
    s = applyRequests(s, { ...fixtures.requests, upsert: [], ended: [v('8')] }, now)
    expect(s.recent.map((r) => r.id)).toEqual(['8', '7', '2'])
  })

  it('updates a stream from its progress alone', () => {
    let s = applySnapshot(emptyState, fixtures.snapshot, now)
    s = applyRequests(s, fixtures.requests, now)
    s = applyRequests(s, { ...fixtures.requests, upsert: [], progress: [{ id: '3', chunks: 9 }] }, now)
    expect(s.active['3']?.chunks).toBe(9)
    expect(s.active['3']?.first_chunk).toBe(fixtures.requests.upsert[0]?.first_chunk)
  })

  it('notices a restart', () => {
    let s = applySnapshot(emptyState, fixtures.snapshot, now)
    s = applySnapshot(s, { ...fixtures.snapshot, epoch: '2026-12-09T11:00:00Z' }, now)
    expect(s.restartedFrom).toBe(fixtures.snapshot.epoch)
  })

  it('keeps the clocks apart', () => {
    const s = applySnapshot(emptyState, fixtures.snapshot, now - 2000)
    expect(s.skew).toBe(2000)
  })

  it('keeps a window of slots, each once', () => {
    const slot = (at: string, requests = 0): Slot => ({
      at,
      requests,
      errors: 0,
      rejected: 0,
      input: 0,
      output: 0,
      chunks: 0,
      active: 0,
      streams: 0,
    })
    const old = [slot('2026-12-09T10:00:00Z'), slot('2026-12-09T10:00:01Z')]
    const out = addSlots(old, [slot('2026-12-09T10:00:01Z', 5), slot('2026-12-09T10:00:02Z')], 2)
    expect(out.map((s) => [s.at.slice(17), s.requests])).toEqual([
      ['01Z', 5],
      ['02Z', 0],
    ])
  })
})
