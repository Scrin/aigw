import { createBrowserRouter } from 'react-router'
import Layout from './components/Layout'
import { basePath } from './lib/base'
import NotFoundPage from './pages/NotFoundPage'
import OverviewPage from './pages/OverviewPage'
import { SessionGate } from './session'

export const routes = [
  {
    path: '/',
    element: (
      <SessionGate>
        <Layout />
      </SessionGate>
    ),
    children: [
      { index: true, element: <OverviewPage /> },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
]

export const router = createBrowserRouter(routes, { basename: basePath() || '/' })
