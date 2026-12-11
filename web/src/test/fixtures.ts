import type {
  AliasesEvent,
  BackendsEvent,
  ClientsEvent,
  RequestsEvent,
  ServerEvent,
  Setting,
  Snapshot,
  StatsEvent,
} from '../api/types'
// Real events, written by the Go tests (go test ./internal/live -update, ./internal/webapi -update).
import aliases from '../../../internal/live/testdata/aliases.json'
import backends from '../../../internal/live/testdata/backends.json'
import clients from '../../../internal/live/testdata/clients.json'
import requests from '../../../internal/live/testdata/requests.json'
import server from '../../../internal/live/testdata/server.json'
import snapshot from '../../../internal/live/testdata/snapshot.json'
import stats from '../../../internal/live/testdata/stats.json'
import settings from '../../../internal/webapi/testdata/settings.json'

export const fixtures = {
  snapshot: snapshot as unknown as Snapshot,
  requests: requests as unknown as RequestsEvent,
  stats: stats as unknown as StatsEvent,
  backends: backends as unknown as BackendsEvent,
  aliases: aliases as unknown as AliasesEvent,
  server: server as unknown as ServerEvent,
  clients: clients as unknown as ClientsEvent,
  settings: settings as Setting[],
}
