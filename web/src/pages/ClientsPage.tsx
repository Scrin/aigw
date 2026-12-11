import { Link } from 'react-router'
import { Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import { formatAgo, formatCompact, formatCosts, formatCount, formatFull, formatRate, humanise } from '../lib/format'
import { sinceText, sum } from '../lib/groups'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

export default function ClientsPage() {
  const clients = useLive((s) => s.clients)
  const groups = useLive((s) => s.groups.clients)
  const server = useLive((s) => s.server)
  const now = useNow()
  if (!server) return <Loading what="the clients" />
  return (
    <Panel title="Clients">
      <Table
        head={[
          'Client',
          'May use',
          'Content capture',
          'In flight',
          'Requests/s',
          'Ended',
          'Refused',
          'Tokens in / out',
          'Cost',
          'Last seen',
        ]}
        right={[3, 4, 5, 6, 7, 8]}
      >
        {clients.map((c) => {
          const g = groups[c.name]
          const refused = Object.entries(g?.rejected ?? {})
            .filter(([, n]) => n > 0)
            .map(([k, n]) => `${humanise(k)}: ${n}`)
            .join(', ')
          return (
            <tr key={c.name}>
              <td className={td}>
                <Link
                  to={`/requests?view=finished&client=${encodeURIComponent(c.name)}`}
                  className="hover:text-zinc-100"
                >
                  {c.name}
                </Link>
              </td>
              <td className={td}>
                {c.backends ? c.backends.join(', ') : <span className="text-zinc-500">every backend</span>}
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
              <td className={td}>{formatAgo(g?.last_seen, now)}</td>
            </tr>
          )
        })}
      </Table>
      <p className="mt-3 text-xs text-zinc-500">
        Requests per second over the last minute; the rest {sinceText(server, formatFull(server.since))}.
      </p>
    </Panel>
  )
}
