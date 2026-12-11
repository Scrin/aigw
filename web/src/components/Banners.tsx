import type { ReactNode } from 'react'
import { useLive } from '../store/live'
import { formatClock, formatFull } from '../lib/format'

function Banner({ kind, children }: { kind: 'warn' | 'bad' | 'info'; children: ReactNode }) {
  const tone = {
    warn: 'border-amber-500/30 bg-amber-500/10 text-amber-200',
    bad: 'border-red-500/30 bg-red-500/10 text-red-200',
    info: 'border-sky-500/30 bg-sky-500/10 text-sky-200',
  }[kind]
  return (
    <div role="status" className={`mb-3 rounded-lg border px-4 py-2 text-sm ${tone}`}>
      {children}
    </div>
  )
}

const byeText: Record<string, string> = {
  shutdown: 'aigw is shutting down.',
  slow: 'This page fell behind the stream.',
  unsupported: "This browser can't follow the stream.",
}

/** What the page should know before reading it: the stream's state, a restart, and aigw's own state. The security
 * relaxations are the Settings page's alone: they don't change from day to day. */
export default function Banners() {
  const connection = useLive((s) => s.connection)
  const bye = useLive((s) => s.bye)
  const lastEvent = useLive((s) => s.lastEvent)
  const restartedFrom = useLive((s) => s.restartedFrom)
  const epoch = useLive((s) => s.epoch)
  const server = useLive((s) => s.server)
  return (
    <>
      {connection === 'reconnecting' && (
        <Banner kind="bad">
          Disconnected; reconnecting… {bye && byeText[bye]} What's shown is as of{' '}
          {lastEvent ? formatClock(lastEvent) : 'the start'}.
        </Banner>
      )}
      {connection === 'closed' && bye === 'unsupported' && <Banner kind="bad">{byeText.unsupported}</Banner>}
      {restartedFrom && epoch && server?.kept && (
        <Banner kind="info">
          aigw restarted at {formatFull(epoch)}; the totals and history from before were kept.
        </Banner>
      )}
      {restartedFrom && epoch && !server?.kept && (
        <Banner kind="info">aigw restarted at {formatFull(epoch)}: every total started again from zero.</Banner>
      )}
      {server?.shutting_down && <Banner kind="warn">aigw is shutting down.</Banner>}
      {server?.store && !server.store.up && (
        <Banner kind="bad">
          aigw's store has been unavailable since {formatClock(server.store.since)}, so aigw refuses every request but
          this UI's: the API and /metrics answer 503, and both probes fail. {server.store.error}
        </Banner>
      )}
      {server && !server.ready && !server.shutting_down && server.store?.up !== false && (
        <Banner kind="warn">aigw isn't ready ({server.readiness.replaceAll('_', ' ')}): /readyz answers 503.</Banner>
      )}
    </>
  )
}

/** The security relaxations in force, for the Settings page. */
export function RelaxationsBanner() {
  const server = useLive((s) => s.server)
  if (!server || server.relaxations.length === 0) return null
  return (
    <Banner kind="warn">
      Security relaxations in force:{' '}
      {server.relaxations.map((r, i) => (
        <span key={r.setting}>
          {i > 0 && '; '}
          <code className="font-mono">{r.setting}</code> ({r.what}
          {r.backends?.length ? `: ${r.backends.join(', ')}` : ''})
        </span>
      ))}
      .
    </Banner>
  )
}
