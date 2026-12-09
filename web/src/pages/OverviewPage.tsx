import { Panel } from '../components/ui'
import { useSession } from '../session'

export default function OverviewPage() {
  const { session } = useSession()
  return (
    <Panel title="Overview">
      <p>{session.user ? `Logged in as ${session.user}.` : 'This UI is open to everyone who reaches aigw.'}</p>
    </Panel>
  )
}
