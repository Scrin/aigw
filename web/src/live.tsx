import { useEffect, useState, type ReactNode } from 'react'
import { connectLive } from './api/stream'
import { LiveContext, LiveStore } from './store/live'
import { useSession } from './session'

/** Follows the live view's stream while the page is open, into a store its children read. */
export function LiveProvider({ children, store: given }: { children: ReactNode; store?: LiveStore }) {
  const { ended } = useSession()
  const [store] = useState(() => given ?? new LiveStore())
  useEffect(() => connectLive(store, ended), [store, ended])
  return <LiveContext.Provider value={store}>{children}</LiveContext.Provider>
}
