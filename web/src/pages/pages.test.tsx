import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, installEventSource } from '../test/eventsource'
import { fixtures } from '../test/fixtures'
import { mockApi, renderAt } from '../test/render'

const alice = { user: 'alice', role: 'viewer', via: 'session' }

/** Renders the app at path, logged in, with the stream's snapshot and the frame after it. */
async function live(path: string) {
  mockApi({ 'GET api/session': alice, 'GET api/settings': fixtures.settings })
  renderAt(path)
  await screen.findByRole('button', { name: 'Log out' })
  await vi.waitFor(() => FakeEventSource.last) // the provider opens it once it has rendered
  FakeEventSource.last.emit('snapshot', fixtures.snapshot)
  FakeEventSource.last.emit('requests', fixtures.requests)
  FakeEventSource.last.emit('stats', fixtures.stats)
}

describe('the pages', () => {
  beforeEach(installEventSource)

  it('the overview shows the figures, what is in flight and what finished', async () => {
    await live('/')
    expect(screen.getByText('live')).toBeInTheDocument()
    const inFlight = screen.getByText('In flight', { selector: 'div' }).parentElement!
    expect(inFlight).toHaveTextContent('1')
    const flying = screen.getByRole('heading', { name: 'In flight (1)' }).closest('section')!
    expect(within(flying).getByText('streaming')).toBeInTheDocument()
    const finished = screen.getByRole('heading', { name: 'Latest finished' }).closest('section')!
    expect(within(finished).getByText('ok')).toBeInTheDocument()
    expect(within(finished).getByText('backend not allowed')).toBeInTheDocument()
    // The relaxations are the Settings page's alone.
    expect(screen.queryByText(/Security relaxations in force/)).not.toBeInTheDocument()
    expect(screen.getByRole('img', { name: /Requests per second/ })).toBeInTheDocument()
  })

  it("a request opens beside the list, with its trace's link", async () => {
    await live('/requests?view=finished&id=1')
    const drawer = screen.getByRole('dialog', { name: 'Request 1' })
    expect(within(drawer).getByText('ollama/gemma4:e2b')).toBeInTheDocument()
    const link = within(drawer).getByRole('link', { name: '0af7651916cd43dd8448eb211c80319c' })
    expect(link.getAttribute('href')).toMatch(
      /^https:\/\/grafana\.example\.com\/explore\?trace=0af7651916cd43dd8448eb211c80319c&from=\d+&to=\d+$/,
    )
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('closing a request keeps the tab and filters it was opened from', async () => {
    // As a person goes: the page opens on In flight, then they switch to Finished, pick a client and open a request.
    await live('/requests')
    await userEvent.click(screen.getByRole('button', { name: /Finished/ }))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Client' }), 'agent')
    await userEvent.click(screen.getAllByRole('row')[1]!) // the one request of agent's
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Finished/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('combobox', { name: 'Client' })).toHaveValue('agent')
  })

  it('a click beside the drawer closes it', async () => {
    await live('/requests')
    await userEvent.click(screen.getByRole('button', { name: /Finished/ }))
    await userEvent.click(screen.getAllByRole('row')[1]!)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await userEvent.click(screen.getByTestId('drawer-backdrop'))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Finished/ })).toHaveAttribute('aria-pressed', 'true')
  })

  it('a finished request on the overview opens on the Finished tab', async () => {
    await live('/')
    const finished = screen.getByRole('heading', { name: 'Latest finished' }).closest('section')!
    await userEvent.click(within(finished).getByText('ok').closest('tr')!)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Finished/ })).toHaveAttribute('aria-pressed', 'true')
  })

  it('the requests can be searched and filtered', async () => {
    await live('/requests?view=finished')
    expect(screen.getAllByRole('row')).toHaveLength(3) // the header and two
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search' }), 'qwen')
    expect(screen.getAllByRole('row')).toHaveLength(2)
    await userEvent.clear(screen.getByRole('searchbox', { name: 'Search' }))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Client' }), 'agent')
    expect(screen.getAllByRole('row')).toHaveLength(2)
  })

  it('a backend opens to its figures', async () => {
    await live('/backends')
    await userEvent.click(screen.getByText(/ollama · static list/))
    expect(screen.getByText('Attempts by outcome')).toBeInTheDocument()
    expect(screen.getByText('chat → gemma4:e2b')).toBeInTheDocument()
  })

  it("a backend's model filter, and what it bounds", async () => {
    await live('/backends')
    await userEvent.click(screen.getByText(/ollama · static list/))
    expect(screen.getByText('Model filter')).toBeInTheDocument()
    expect(screen.getByText('gemma4:*, bge-m3:*')).toBeInTheDocument()
    expect(screen.getByText('Its model list is static, from the config file.')).toBeInTheDocument()
    await userEvent.click(screen.getByText(/vllm · static list/))
    expect(screen.getByText('*-base')).toBeInTheDocument()
    expect(
      screen.getByText('Names it doesn’t list are forwarded only when the filter lets them through.'),
    ).toBeInTheDocument()
    expect(screen.getByTitle("forwards models it doesn't list, if the filter lets them through")).toBeInTheDocument()
  })

  it("each client's models, a pattern for a backend it may not use struck through", async () => {
    await live('/clients')
    FakeEventSource.last.emit('clients', fixtures.clients)
    const ci = (await screen.findByText('the CI pipeline')).closest('tr')!
    expect(within(ci).getByText('ollama/gemma*')).toBeInTheDocument()
    expect(within(ci).getByText('*/*-base')).toBeInTheDocument()
    expect(within(ci).getByLabelText('vllm/qwen3* (inactive)')).toHaveAttribute(
      'title',
      'inactive: the client may not use backend vllm',
    )
    const restricted = screen.getByRole('link', { name: 'restricted' }).closest('tr')!
    expect(within(restricted).getByText('ollama/bge-m3*')).toBeInTheDocument()
    const agent = screen.getByRole('link', { name: 'agent' }).closest('tr')!
    expect(within(agent).getByText('every model')).toBeInTheDocument()
  })

  it("how much of each client's spending limits is used", async () => {
    await live('/clients')
    FakeEventSource.last.emit('snapshot', fixtures.snapshot) // before the day ended in the stats
    const agent = screen.getByRole('link', { name: 'agent' }).closest('tr')!
    const day = within(agent).getByRole('meter', { name: 'agent: spending this day' })
    expect(day).toHaveAttribute('aria-valuenow', '75')
    expect(day.parentElement).toHaveAttribute('title', '€0.5 of €1.00\nUS$0.3 of US$1.20')
    expect(day.parentElement).toHaveTextContent(/^day 75%resets in 13 h 59 min/)
    expect(day.parentElement).toHaveTextContent('+3 calls of unknown cost')
    // Over its limit, and counted only since aigw started, which is after the month did.
    const month = within(agent).getByRole('meter', { name: 'agent: spending this month' })
    expect(month).toHaveAttribute('aria-valuenow', '100')
    expect(month.parentElement).toHaveTextContent('month 104% used up')
    expect(month.parentElement).toHaveTextContent(/counted since 8 Dec 2026, .*, when aigw started/)
    const restricted = screen.getByRole('link', { name: 'restricted' }).closest('tr')!
    expect(within(restricted).getByText('no limit')).toBeInTheDocument()
    // The next day begins without a call.
    FakeEventSource.last.emit('stats', fixtures.stats)
    expect(day).toHaveAttribute('aria-valuenow', '0')
    // A client whose use isn't known yet shows its limit.
    FakeEventSource.last.emit('clients', fixtures.clients)
    const ci = (await screen.findByText('the CI pipeline')).closest('tr')!
    expect(within(ci).getByText('5 EUR')).toBeInTheDocument()
  })

  it('the clients, models and aliases', async () => {
    await live('/clients')
    expect(screen.getByRole('link', { name: 'agent' })).toBeInTheDocument()
    expect(screen.getByText('SPAN_ONLY')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('link', { name: 'Models' }))
    expect(screen.getAllByText('ollama/gemma4:e2b')).toHaveLength(2) // the model, and the alias's target
    expect(screen.getByText('chat')).toBeInTheDocument()
  })

  it("aigw's status", async () => {
    await live('/status')
    expect(screen.getByText('1.2.3')).toBeInTheDocument()
    expect(screen.getByText('Credential checks')).toBeInTheDocument()
    expect(screen.getByText('42')).toBeInTheDocument()
    const store = screen.getByRole('heading', { name: 'Store' }).closest('section')!
    expect(within(store).getByText('sqlite')).toBeInTheDocument()
    expect(within(store).getByText(/^up since/)).toBeInTheDocument()
    expect(within(store).getByText('migrate')).toBeInTheDocument()
    expect(within(store).getByText(/last saved .* ago, 0 waiting/)).toBeInTheDocument()
  })

  it('says when the store is down, and what aigw refuses', async () => {
    await live('/status')
    FakeEventSource.last.emit('server', fixtures.server)
    expect(screen.getByText(/aigw's store has been unavailable since/)).toHaveTextContent('disk full')
    const store = screen.getByRole('heading', { name: 'Store' }).closest('section')!
    expect(within(store).getByText(/^down since/)).toBeInTheDocument()
    // The store, not the backends, is why aigw isn't ready: one banner says so.
    expect(screen.queryByText(/aigw isn't ready/)).not.toBeInTheDocument()
  })

  it('the settings, filtered', async () => {
    await live('/settings')
    expect(await screen.findByText('ui.enabled')).toBeInTheDocument()
    expect(screen.getByText(/Security relaxations in force/)).toHaveTextContent('metrics_auth_none')
    await userEvent.type(screen.getByRole('searchbox', { name: 'Filter' }), 'session.idle')
    expect(screen.getAllByRole('row')).toHaveLength(2)
  })

  it('says when the stream is lost, and keeps what it had', async () => {
    await live('/')
    FakeEventSource.last.fail(false)
    expect(screen.getByText(/Disconnected; reconnecting/)).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'In flight (1)' })).toBeInTheDocument()
  })

  it('says when aigw restarted, and whether the totals were kept', async () => {
    await live('/')
    const notKept = { ...fixtures.snapshot.server, kept: false }
    FakeEventSource.last.emit('snapshot', { ...fixtures.snapshot, epoch: '2026-12-09T11:00:00Z', server: notKept })
    expect(screen.getByText(/aigw restarted/)).toHaveTextContent('every total started again from zero')
    const kept = { ...fixtures.snapshot.server, started: '2026-12-09T12:00:00Z' }
    FakeEventSource.last.emit('snapshot', { ...fixtures.snapshot, epoch: '2026-12-09T12:00:00Z', server: kept })
    expect(screen.getByText(/aigw restarted/)).toHaveTextContent('the totals and history from before were kept')
    expect(screen.getByRole('heading', { name: /^Since .*aigw up/ })).toBeInTheDocument()
  })
})

describe('a request', () => {
  beforeEach(installEventSource)

  it('refused, took as long as it took to refuse; streaming, shows its first chunk', async () => {
    await live('/requests?view=finished')
    const refused = screen.getByText('backend not allowed').closest('tr')!
    const v = fixtures.snapshot.recent.find((r) => r.phase === 'rejected')!
    expect(Date.parse(v.ended!) - Date.parse(v.arrived)).toBe(0)
    expect(refused).toHaveTextContent('0 ms')
    await userEvent.click(screen.getByRole('button', { name: /In flight/ }))
    const streaming = screen.getByText('streaming').closest('tr')!
    expect(streaming).toHaveTextContent('400 ms') // its first chunk, 400 ms after it arrived
  })
})
