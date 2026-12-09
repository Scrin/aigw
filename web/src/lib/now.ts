import { useEffect, useState } from 'react'
import { useLive } from '../store/live'

/** The server's time now, in ms, updated every interval: the browser's clock corrected by the difference the stream
 * measured, so elapsed times agree with aigw's. */
export function useNow(interval = 1000): number {
  const skew = useLive((s) => s.skew)
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), interval)
    return () => clearInterval(id)
  }, [interval])
  return now + skew
}
