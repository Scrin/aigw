import { createContext, useContext, useSyncExternalStore } from 'react'
import type {
  AliasView,
  AliasesEvent,
  BackendView,
  BackendsEvent,
  ClientView,
  Groups,
  History,
  Internals,
  RequestView,
  RequestsEvent,
  ServerEvent,
  ClientsEvent,
  ServerView,
  Slot,
  Snapshot,
  StatsEvent,
} from '../api/types'

/** How the stream stands: connecting at first, live once a snapshot came, reconnecting after it broke, or closed when
 * the page stopped trying (the session ended). */
export type Connection = 'connecting' | 'live' | 'reconnecting' | 'closed'

/** Everything the live view knows, as the stream told it. */
export interface LiveState {
  connection: Connection
  /** Why aigw last ended the stream, from its bye: shutdown, slow, session_ended. */
  bye?: string
  /** When the last event came, by the browser's clock, in ms. */
  lastEvent?: number
  /** The server's clock minus the browser's, in ms: elapsed times count from the server's. */
  skew: number
  seq: number
  epoch?: string
  /** The epoch before a reconnect found a new one: aigw restarted, and its totals started again. */
  restartedFrom?: string
  server?: ServerView
  clients: ClientView[]
  backends: BackendView[]
  aliases: AliasView[]
  /** Requests in flight, by ID. */
  active: Record<string, RequestView>
  /** Finished requests, newest first, at most server.recent_limit. */
  recent: RequestView[]
  groups: Groups
  history: History
  internals?: Internals
}

export const emptyState: LiveState = {
  connection: 'connecting',
  skew: 0,
  seq: 0,
  clients: [],
  backends: [],
  aliases: [],
  active: {},
  recent: [],
  groups: { backends: {}, clients: {}, models: {}, aliases: {} },
  history: { global: [], backends: {} },
}

const skewOf = (iso: string, now: number) => Date.parse(iso) - now

export function applySnapshot(s: LiveState, snap: Snapshot, now: number): LiveState {
  const active: Record<string, RequestView> = {}
  for (const v of snap.active) active[v.id] = v
  return {
    ...s,
    connection: 'live',
    bye: undefined,
    lastEvent: now,
    skew: skewOf(snap.now, now),
    seq: snap.seq,
    epoch: snap.epoch,
    restartedFrom: s.epoch && s.epoch !== snap.epoch ? s.epoch : s.restartedFrom,
    server: snap.server,
    clients: snap.clients,
    backends: snap.backends,
    aliases: snap.aliases,
    active,
    recent: snap.recent,
    groups: { ...snap.groups },
    history: snap.history,
    internals: snap.internals,
  }
}

export function applyRequests(s: LiveState, ev: RequestsEvent, now: number): LiveState {
  const active = { ...s.active }
  for (const v of ev.upsert) active[v.id] = v
  for (const p of ev.progress) {
    const v = active[p.id]
    if (v) active[p.id] = { ...v, chunks: p.chunks, first_chunk: p.first_chunk ?? v.first_chunk }
  }
  let recent = s.recent
  if (ev.ended.length > 0) {
    const ended = new Set(ev.ended.map((v) => v.id))
    for (const id of ended) delete active[id]
    // A request that ended just before a snapshot can come again in the frame after it: the newer copy wins.
    recent = [...[...ev.ended].reverse(), ...recent.filter((v) => !ended.has(v.id))].slice(
      0,
      s.server?.recent_limit ?? Infinity,
    )
  }
  return { ...s, ...seen(ev, now), active, recent }
}

/** A series' slots with the new ones added: a slot already there is replaced, and the oldest go past max. */
export function addSlots(old: Slot[], add: Slot[], max: number): Slot[] {
  if (add.length === 0) return old
  const fresh = new Set(add.map((s) => s.at))
  return [...old.filter((s) => !fresh.has(s.at)), ...add]
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
    .slice(-max)
}

export function applyStats(s: LiveState, ev: StatsEvent, now: number): LiveState {
  const max = s.server ? Math.ceil(s.server.window / s.server.resolution) : Infinity
  const backends: Record<string, Slot[]> = { ...s.history.backends }
  for (const [name, slots] of Object.entries(ev.slots.backends))
    backends[name] = addSlots(backends[name] ?? [], slots, max)
  const g = ev.groups
  return {
    ...s,
    ...seen(ev, now),
    groups: {
      global: g.global ?? s.groups.global,
      backends: { ...s.groups.backends, ...g.backends },
      clients: { ...s.groups.clients, ...g.clients },
      models: { ...s.groups.models, ...g.models },
      aliases: { ...s.groups.aliases, ...g.aliases },
    },
    history: { global: addSlots(s.history.global, ev.slots.global, max), backends },
    internals: ev.internals,
  }
}

/** Replaces the items with the same name, keeping the order. */
function replaceByName<T extends { name: string }>(old: T[], changed: T[]): T[] {
  const by = new Map(changed.map((v) => [v.name, v]))
  return old.map((v) => by.get(v.name) ?? v)
}

export const applyBackends = (s: LiveState, ev: BackendsEvent, now: number): LiveState => ({
  ...s,
  ...seen(ev, now),
  backends: replaceByName(s.backends, ev.backends),
})

export const applyAliases = (s: LiveState, ev: AliasesEvent, now: number): LiveState => ({
  ...s,
  ...seen(ev, now),
  aliases: replaceByName(s.aliases, ev.aliases),
})

export const applyClients = (s: LiveState, ev: ClientsEvent, now: number): LiveState => ({
  ...s,
  ...seen(ev, now),
  clients: ev.clients,
})

export const applyServer = (s: LiveState, ev: ServerEvent, now: number): LiveState => ({
  ...s,
  ...seen(ev, now),
  server: s.server && { ...s.server, ready: ev.ready, shutting_down: ev.shutting_down, store: ev.store },
})

/** What every event updates: the sequence, when it came, and the clocks' difference. */
function seen(ev: { seq: number; now: string }, now: number) {
  return { seq: ev.seq, lastEvent: now, skew: skewOf(ev.now, now) }
}

/** The live view's store: the state, and who to tell when it changes. */
export class LiveStore {
  private state: LiveState
  private listeners = new Set<() => void>()

  constructor(state: LiveState = emptyState) {
    this.state = state
  }

  get = (): LiveState => this.state

  update(f: (s: LiveState) => LiveState) {
    this.state = f(this.state)
    this.listeners.forEach((l) => l())
  }

  subscribe = (l: () => void) => {
    this.listeners.add(l)
    return () => {
      this.listeners.delete(l)
    }
  }
}

export const LiveContext = createContext<LiveStore | null>(null)

/** A part of the live state. The selector must return something the state holds, not a new object each time. */
export function useLive<T>(select: (s: LiveState) => T): T {
  const store = useContext(LiveContext)
  if (!store) throw new Error('useLive outside the live view')
  return useSyncExternalStore(store.subscribe, () => select(store.get()))
}
