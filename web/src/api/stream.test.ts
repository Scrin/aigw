import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { installEventSource, FakeEventSource } from '../test/eventsource'
import { fixtures } from '../test/fixtures'
import { LiveStore } from '../store/live'
import { connectLive, reopenAfter } from './stream'

describe('following the stream', () => {
  beforeEach(installEventSource)
  afterEach(() => vi.useRealTimers())

  it('fills the store from the snapshot and the events', () => {
    const store = new LiveStore()
    const stop = connectLive(store, () => {})
    expect(FakeEventSource.last.url).toBe('api/stream')
    expect(store.get().connection).toBe('connecting')
    FakeEventSource.last.emit('snapshot', fixtures.snapshot)
    FakeEventSource.last.emit('requests', fixtures.requests)
    expect(store.get().connection).toBe('live')
    expect(store.get().active['3']?.phase).toBe('streaming')
    stop()
    expect(FakeEventSource.last.readyState).toBe(FakeEventSource.CLOSED)
  })

  it('opens the stream again after a gap in the sequence', () => {
    const store = new LiveStore()
    connectLive(store, () => {})
    FakeEventSource.last.emit('snapshot', fixtures.snapshot)
    FakeEventSource.last.emit('requests', { ...fixtures.requests, seq: fixtures.snapshot.seq + 5 })
    expect(FakeEventSource.opened).toHaveLength(2)
    expect(FakeEventSource.opened[0]?.readyState).toBe(FakeEventSource.CLOSED)
    expect(store.get().active['3']).toBeUndefined()
  })

  it('shows the login when aigw ends the session', () => {
    const ended = vi.fn()
    const store = new LiveStore()
    connectLive(store, ended)
    FakeEventSource.last.emit('snapshot', fixtures.snapshot)
    FakeEventSource.last.emit('bye', { reason: 'session_ended' })
    expect(ended).toHaveBeenCalledOnce()
    expect(store.get().connection).toBe('closed')
  })

  it('lets the browser reconnect after a network error, and says so', () => {
    const store = new LiveStore()
    connectLive(store, () => {})
    FakeEventSource.last.emit('snapshot', fixtures.snapshot)
    FakeEventSource.last.emit('bye', { reason: 'shutdown' })
    FakeEventSource.last.fail(false)
    expect(store.get().connection).toBe('reconnecting')
    expect(store.get().bye).toBe('shutdown')
    expect(FakeEventSource.opened).toHaveLength(1)
  })

  it('after an HTTP error, shows the login without a session, or tries again later', async () => {
    vi.useFakeTimers()
    const answers = [
      new Response('log in first', { status: 401 }),
      Response.json({ user: 'alice', role: 'viewer', via: 'session' }),
    ]
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => answers.shift()!),
    )
    const ended = vi.fn()
    const store = new LiveStore()
    connectLive(store, ended)
    FakeEventSource.last.fail(true)
    await vi.waitFor(() => expect(ended).toHaveBeenCalledOnce())

    const other = new LiveStore()
    connectLive(other, ended)
    FakeEventSource.last.fail(true)
    await vi.advanceTimersByTimeAsync(reopenAfter)
    expect(FakeEventSource.opened).toHaveLength(3)
    expect(ended).toHaveBeenCalledOnce()
  })
})
