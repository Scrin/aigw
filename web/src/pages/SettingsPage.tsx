import { useEffect, useMemo, useState } from 'react'
import { api } from '../api/client'
import type { Setting } from '../api/types'
import { RelaxationsBanner } from '../components/Banners'
import { ErrorBox, Loading, Panel } from '../components/ui'
import { Table, td } from '../components/Table'

/** The effective settings, as aigw check-config prints them: every setting, its value and where it came from. */
export default function SettingsPage() {
  const [settings, setSettings] = useState<Setting[]>()
  const [error, setError] = useState<unknown>()
  const [q, setQ] = useState('')
  useEffect(() => {
    api.settings().then(setSettings, setError)
  }, [])
  const shown = useMemo(() => {
    const needle = q.trim().toLowerCase()
    return (settings ?? []).filter((s) => !needle || `${s.key} ${s.value} ${s.source}`.toLowerCase().includes(needle))
  }, [settings, q])
  if (error) return <ErrorBox error={error} what="the settings" />
  if (!settings) return <Loading what="the settings" />
  return (
    <>
      <RelaxationsBanner />
      <Panel
        title="Settings"
        aside={
          <input
            type="search"
            aria-label="Filter"
            placeholder="Filter"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            className="rounded-md border border-zinc-700 bg-zinc-900 px-2 py-1 text-sm text-zinc-200"
          />
        }
      >
        <p className="mb-3 text-xs text-zinc-500">
          As aigw check-config prints them: hashes are masked, secrets are only ever named. The file is read once at
          startup, so these are in force until the next restart.
        </p>
        <Table head={['Setting', 'Value', 'From']}>
          {shown.map((s) => (
            <tr key={s.key}>
              <td className={`${td} font-mono text-xs`}>{s.key}</td>
              <td className={`${td} font-mono text-xs break-all`}>{s.value}</td>
              <td className={`${td} text-xs text-zinc-400`}>{s.source}</td>
            </tr>
          ))}
        </Table>
      </Panel>
    </>
  )
}
