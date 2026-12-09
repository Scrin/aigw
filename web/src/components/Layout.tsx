import { NavLink, Outlet } from 'react-router'
import { useSession } from '../session'
import { useLive } from '../store/live'
import Banners from './Banners'
import Logo from './Logo'

const pages: [string, string][] = [
  ['/requests', 'Requests'],
  ['/backends', 'Backends'],
  ['/clients', 'Clients'],
  ['/models', 'Models'],
  ['/status', 'Status'],
  ['/settings', 'Settings'],
]

/** Whether the stream is live, as a dot and a word. */
function Connection() {
  const c = useLive((s) => s.connection)
  const version = useLive((s) => s.server?.version)
  const [dot, word] =
    c === 'live'
      ? ['bg-[var(--status-good)]', 'live']
      : c === 'connecting'
        ? ['bg-[var(--status-warning)]', 'connecting']
        : ['bg-[var(--status-critical)]', c === 'closed' ? 'stopped' : 'reconnecting']
  return (
    <span className="flex items-center gap-1.5" title={version ? `aigw ${version}` : undefined}>
      <span className={`size-2 rounded-full ${dot} ${c === 'live' ? 'animate-pulse' : ''}`} aria-hidden />
      {word}
    </span>
  )
}

const navLink = ({ isActive }: { isActive: boolean }) =>
  `relative px-1 py-3.5 text-sm whitespace-nowrap transition-colors ${
    isActive
      ? 'text-zinc-50 after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:rounded-full after:bg-gradient-to-r after:from-indigo-400 after:to-violet-400'
      : 'text-zinc-400 hover:text-zinc-200'
  }`

export default function Layout() {
  const { session, logout } = useSession()
  return (
    <div className="min-h-screen">
      <div className="h-0.5 bg-gradient-to-r from-indigo-500 via-violet-500 to-indigo-500" />
      <header className="sticky top-0 z-10 border-b border-zinc-800 bg-zinc-950/85 backdrop-blur">
        <div className="mx-auto flex max-w-[1600px] flex-wrap items-center gap-x-6 px-4 sm:flex-nowrap sm:px-6">
          <NavLink to="/" className="flex items-center gap-2 py-2.5 font-semibold tracking-tight text-zinc-50 sm:py-0">
            <Logo />
            aigw
          </NavLink>
          <nav className="order-last flex w-full gap-4 overflow-x-auto sm:order-none sm:w-auto sm:gap-5">
            <NavLink to="/" end className={navLink}>
              Overview
            </NavLink>
            {pages.map(([to, label]) => (
              <NavLink key={to} to={to} className={navLink}>
                {label}
              </NavLink>
            ))}
          </nav>
          <div className="ml-auto flex items-center gap-3 text-xs text-zinc-500">
            <Connection />
            {session.via === 'none' ? (
              <span title="ui.auth is none: anyone who reaches aigw can see this">Open to everyone</span>
            ) : (
              <>
                <span>
                  {session.user} <span className="text-zinc-600">({session.role})</span>
                </span>
                {session.via === 'session' && (
                  <button type="button" onClick={() => void logout()} className="hover:text-zinc-300">
                    Log out
                  </button>
                )}
              </>
            )}
          </div>
        </div>
      </header>
      <main className="mx-auto max-w-[1600px] px-4 py-5 sm:px-6">
        <Banners />
        <Outlet />
      </main>
      <footer className="mx-auto max-w-[1600px] px-4 pb-6 text-xs text-zinc-600 sm:px-6">
        aigw is free software under the{' '}
        <a
          href="https://www.gnu.org/licenses/gpl-3.0.html"
          target="_blank"
          rel="noreferrer"
          className="hover:text-zinc-400"
        >
          GNU General Public License, version 3 or later
        </a>
        {' · '}
        <a href="https://github.com/Scrin/aigw" target="_blank" rel="noreferrer" className="hover:text-zinc-400">
          Source
        </a>
      </footer>
    </div>
  )
}
