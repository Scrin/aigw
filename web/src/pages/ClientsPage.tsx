import { Fragment, useState } from 'react'
import { Link } from 'react-router'
import { Badge } from '../components/badges'
import { ModelPatterns } from '../components/ModelPatterns'
import { SpendingUse } from '../components/SpendingUse'
import { ErrorBox, Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import { formatAgo, formatCompact, formatCosts, formatCount, formatFull, formatRate, humanise } from '../lib/format'
import { sinceText, sum } from '../lib/groups'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'
import { useSession } from '../session'
import { Audit, ManageClient, NewClient, useClientList } from './ClientAdmin'

const heldText = { file_defines: 'held back: the config file defines it', invalid: 'held back: invalid' }

export default function ClientsPage() {
  const clients = useLive((s) => s.clients)
  const groups = useLive((s) => s.groups.clients)
  const server = useLive((s) => s.server)
  const { session } = useSession()
  const admin = session.role === 'admin'
  const { list, error, reload } = useClientList()
  const [adding, setAdding] = useState(false)
  const [open, setOpen] = useState<string>()
  const now = useNow()
  if (!server) return <Loading what="the clients" />
  const editable = admin && list?.editable
  const record = (name: string) => list?.clients.find((r) => r.name === name && r.source === 'store')
  return (
    <div className="grid gap-4">
      <Panel
        title="Clients"
        aside={
          editable && (
            <button
              className="rounded bg-sky-600 px-3 py-1 text-xs text-white hover:bg-sky-500"
              onClick={() => setAdding((a) => !a)}
            >
              {adding ? 'Cancel' : 'New client'}
            </button>
          )
        }
      >
        {error !== undefined && admin && <ErrorBox error={error} what="the clients' details" />}
        {adding && (
          <div className="mb-4 rounded border border-zinc-800 p-3">
            <NewClient
              billing={list}
              onDone={() => {
                setAdding(false)
                reload()
              }}
            />
          </div>
        )}
        <Table
          head={[
            'Client',
            'Source',
            'May use',
            'Models',
            'Content capture',
            'In flight',
            'Requests/s',
            'Ended',
            'Refused',
            'Tokens in / out',
            'Cost',
            'Spending limits',
            'Last seen',
            '',
          ]}
          right={[5, 6, 7, 8, 9, 10]}
        >
          {clients.map((c) => {
            const g = groups[c.name]
            const refused = Object.entries(g?.rejected ?? {})
              .filter(([, n]) => n > 0)
              .map(([k, n]) => `${humanise(k)}: ${n}`)
              .join(', ')
            const rec = record(c.name)
            const key = `${c.source}/${c.name}`
            return (
              <Fragment key={key}>
                <tr>
                  <td className={td}>
                    <Link
                      to={`/requests?view=finished&client=${encodeURIComponent(c.name)}`}
                      className="hover:text-zinc-100"
                    >
                      {c.name}
                    </Link>
                    {c.description && <div className="text-xs text-zinc-500">{c.description}</div>}
                  </td>
                  <td className={td}>
                    <span className="flex flex-wrap gap-1">
                      <Badge kind={c.source === 'store' ? 'live' : 'dim'}>
                        {c.source === 'store' ? 'web UI' : 'config file'}
                      </Badge>
                      {!c.enabled && <Badge kind="wait">disabled</Badge>}
                      {c.held_back && (
                        <Badge kind="bad" title={rec?.why}>
                          {heldText[c.held_back]}
                        </Badge>
                      )}
                    </span>
                  </td>
                  <td className={td}>
                    {c.backends ? c.backends.join(', ') : <span className="text-zinc-500">every backend</span>}
                  </td>
                  <td className={td}>
                    <ModelPatterns models={c.models} backends={c.backends} />
                  </td>
                  <td className={td}>{c.capture_content}</td>
                  <td className={num}>{g ? formatCount(g.active) : '–'}</td>
                  <td className={num}>{g ? formatRate(g.rates['1m'].requests) : '–'}</td>
                  <td className={num}>{g ? formatCount(g.requests) : '–'}</td>
                  <td className={num} title={refused}>
                    {g ? formatCount(sum(g.rejected)) : '–'}
                  </td>
                  <td className={num}>
                    {g ? `${formatCompact(g.tokens.input)} / ${formatCompact(g.tokens.output)}` : '–'}
                  </td>
                  <td className={num}>{g ? formatCosts(g.cost) : '–'}</td>
                  <td className={td}>
                    {/* A held-back client spends nothing, and may share its name with the file's, which does. */}
                    <SpendingUse
                      client={c.name}
                      limits={c.limits}
                      uses={c.held_back ? undefined : g?.spending}
                      now={now}
                    />
                  </td>
                  <td className={td}>{formatAgo(g?.last_seen, now)}</td>
                  <td className={td}>
                    {editable && rec && (
                      <button
                        className="rounded border border-zinc-700 px-2 py-0.5 text-xs hover:bg-zinc-800"
                        onClick={() => setOpen(open === key ? undefined : key)}
                        aria-expanded={open === key}
                      >
                        Manage
                      </button>
                    )}
                    {editable && c.source === 'file' && (
                      <span className="text-xs text-zinc-500">defined in the config file</span>
                    )}
                  </td>
                </tr>
                {open === key && rec && (
                  <tr>
                    <td colSpan={14} className="border-t border-zinc-800/70 bg-zinc-900/40 p-4">
                      <ManageClient key={rec.revision} c={rec} billing={list} onDone={reload} />
                    </td>
                  </tr>
                )}
              </Fragment>
            )
          })}
        </Table>
        <p className="mt-3 text-xs text-zinc-500">
          Requests per second over the last minute; the rest {sinceText(server, formatFull(server.since))}.
        </p>
      </Panel>
      {editable && <Audit />}
    </div>
  )
}
