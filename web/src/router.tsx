import { createBrowserRouter } from 'react-router'
import Layout from './components/Layout'
import { basePath } from './lib/base'
import { LiveProvider } from './live'
import BackendsPage from './pages/BackendsPage'
import ClientsPage from './pages/ClientsPage'
import ModelsPage from './pages/ModelsPage'
import NotFoundPage from './pages/NotFoundPage'
import OverviewPage from './pages/OverviewPage'
import RequestsPage from './pages/RequestsPage'
import SettingsPage from './pages/SettingsPage'
import StatusPage from './pages/StatusPage'
import { SessionGate } from './session'

export const routes = [
  {
    path: '/',
    element: (
      <SessionGate>
        <LiveProvider>
          <Layout />
        </LiveProvider>
      </SessionGate>
    ),
    children: [
      { index: true, element: <OverviewPage /> },
      { path: 'requests', element: <RequestsPage /> },
      { path: 'backends', element: <BackendsPage /> },
      { path: 'clients', element: <ClientsPage /> },
      { path: 'models', element: <ModelsPage /> },
      { path: 'status', element: <StatusPage /> },
      { path: 'settings', element: <SettingsPage /> },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
]

export const router = createBrowserRouter(routes, { basename: basePath() || '/' })
