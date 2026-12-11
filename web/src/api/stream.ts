import { api } from './client'
import type {
  AliasesEvent,
  BackendsEvent,
  ClientsEvent,
  RequestsEvent,
  ServerEvent,
  Snapshot,
  StatsEvent,
} from './types'
import {
  applyAliases,
  applyBackends,
  applyClients,
  applyRequests,
  applyServer,
  applySnapshot,
  applyStats,
  type LiveState,
  type LiveStore,
} from '../store/live'

/** How long the page waits before opening the stream again after aigw refused it with an HTTP error (a 503 while too
 * many streams are open, say), which EventSource doesn't retry by itself. A network error it retries itself. */
export const reopenAfter = 5_000

/** Follows the live view's stream into the store until stopped: the snapshot, then every event. A gap in the
 * sequence, which one connection can't have, opens it again for a fresh snapshot. When aigw ends the session, or the
 * stream is refused for want of one, it stops and calls onSessionEnded. */
export function connectLive(store: LiveStore, onSessionEnded: () => void): () => void {
  let es: EventSource | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let stopped = false

  const stop = () => {
    stopped = true
    es?.close()
    clearTimeout(timer)
    store.update((s) => ({ ...s, connection: 'closed' }))
  }
  const sessionEnded = () => {
    stop()
    onSessionEnded()
  }
  const reopen = () => {
    es?.close()
    store.update((s) => ({ ...s, connection: 'reconnecting' }))
    open()
  }

  function on<T extends { seq: number }>(name: string, apply: (s: LiveState, ev: T, now: number) => LiveState) {
    es?.addEventListener(name, (e) => {
      const ev = JSON.parse((e as MessageEvent<string>).data) as T
      const s = store.get()
      if (name !== 'snapshot' && s.connection === 'live' && ev.seq > s.seq + 1) {
        reopen()
        return
      }
      store.update((st) => apply(st, ev, Date.now()))
    })
  }

  function open() {
    if (stopped) return
    if (typeof EventSource === 'undefined') {
      store.update((s) => ({ ...s, connection: 'closed', bye: 'unsupported' }))
      return
    }
    es = new EventSource('api/stream')
    on<Snapshot>('snapshot', applySnapshot)
    on<RequestsEvent>('requests', applyRequests)
    on<StatsEvent>('stats', applyStats)
    on<BackendsEvent>('backends', applyBackends)
    on<AliasesEvent>('aliases', applyAliases)
    on<ServerEvent>('server', applyServer)
    on<ClientsEvent>('clients', applyClients)
    es.addEventListener('ping', (e) => {
      const { now } = JSON.parse((e as MessageEvent<string>).data) as { now: string }
      store.update((s) => ({ ...s, lastEvent: Date.now(), skew: Date.parse(now) - Date.now() }))
    })
    es.addEventListener('bye', (e) => {
      const { reason } = JSON.parse((e as MessageEvent<string>).data) as { reason: string }
      store.update((s) => ({ ...s, bye: reason }))
      if (reason === 'session_ended') sessionEnded()
    })
    es.onerror = () => {
      if (stopped) return
      store.update((s) => ({ ...s, connection: 'reconnecting' }))
      if (es?.readyState !== EventSource.CLOSED) return // the browser tries again by itself
      // An HTTP error: a 401 once the session ended, or a 503 while too many streams are open.
      es.close()
      api.session().then(
        (session) => {
          if (stopped) return
          if (!session) sessionEnded()
          else timer = setTimeout(open, reopenAfter)
        },
        () => {
          timer = setTimeout(open, reopenAfter)
        },
      )
    }
  }

  open()
  return stop
}
