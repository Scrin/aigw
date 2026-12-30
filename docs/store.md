# The store

aigw can keep state across restarts in a store. It's optional: without `store.driver`, aigw has no store and is as
stateless as it always was, and every feature works as before. SQLite is the first store; others can follow behind
the same interfaces ([architecture](architecture.md#the-store)).

What it keeps is switched on one feature at a time: the web UI's live view across restarts (`store.live`), its
logins across a clean restart (`store.sessions`), and clients that admins make in the web UI (`store.clients`). What
clients spent, which their spending limits count from, is kept with any store unless it's switched off
(`store.spending`).

## What configuring a store means

**aigw runs only while its store works.** The store may hold configuration that stops something from happening (a
disabled client, a revoked token), so aigw never serves without it:

- **At startup**, aigw opens the store before anything listens. If it can't (its directory is missing or not
  writable, another aigw holds it, the filesystem has no WAL, its schema is newer than this aigw knows, or it doesn't
  answer within `store.timeout`), aigw stops with a CRITICAL line saying what failed and what to change. With
  `store.clients`, clients the store holds but can't give back stop aigw too: it never starts without clients that
  might disable or revoke something. So does kept spending it can't read, as starting from zero would lift every
  limit. `aigw check-config` doesn't open the store, so these show only at startup.
- **While running**, aigw checks the store every `store.ping_interval` (5 s) with a tiny write, so a full disk, a
  filesystem gone read-only, an I/O error or a database file removed or replaced underneath aigw all count. One
  failed check, or one unanswered within `store.ping_timeout` (5 s), marks the store down.
- **While the store is down**, aigw refuses everything except the web UI:
  - every API request gets 503 before authentication, in its API's error shape, with `Retry-After`: "aigw's store is
    unavailable, so aigw refuses requests until it's back";
  - `/metrics` answers 503, so the scrape fails, `up` drops to 0 and generic "target down" alerts fire;
  - unknown paths, and the root for anything but a browser, answer 503;
  - `/readyz` answers 503, whatever `server.readiness` says, and `/healthz` answers 503, so an orchestrator restarts
    aigw (which stops at startup until the store is back);
  - the web UI stays reachable, so whoever looks can see what's wrong: every page shows a banner with the store's
    error. UI users come from the config file, not the store, so logging in still works. A browser opening the root
    is still sent to the UI.
- **Requests already running** when the store goes down run to their end: they started while the store was healthy.
- **When the store answers again**, the next successful check lifts every refusal and both probes recover, with no
  restart.

So the store must be at least as available as aigw has to be. A store on a local volume of the machine aigw runs on
is the usual choice.

## The live view

With `store.live.enabled`, a restart changes little in the web UI: the recent requests, the totals and the history
are still there afterwards, and only what happened during the downtime is missing.

| Kept | How it comes back |
|---|---|
| The recent requests (the last `ui.recent_requests`) | The newest that ended within `store.live.max_age`, with the same IDs |
| The totals of the gateway and of each backend, client, model and alias | As at the last save; those of names no longer in the config are dropped |
| The history: the gateway's and backends' slots, and the coarser ones of clients, models and aliases | The slots within `ui.history.window`; none of the fine ones if `ui.history.resolution` changed |
| The next request ID, and when the totals began | Counting carries on; the UI's totals say "since" that time |

| Not kept | Why |
|---|---|
| Requests in flight | At a clean stop they finish, or are cut, before the last save, and are kept as finished. A crash loses them, with up to one `store.live.flush_interval` of the rest |
| Credential checks, telemetry export, HTTP requests in flight, Go's runtime | They describe the process, not the gateway's history |
| Backend state, discovery, whether aliases route | Discovery finds them again within seconds |

- **Saved behind.** Every `store.live.flush_interval` (5 s), what changed since the last save goes in one
  transaction: the requests that ended, the totals that changed, the slots that are complete. The gateway never waits
  for a save. A save that fails keeps what's waiting for the next, up to `ui.recent_requests` (beyond that the oldest
  are dropped and counted), and makes aigw check the store at once: a store that has really failed is down, with all
  that means above. The last save runs at shutdown, once every request has ended.
- **Restored before aigw listens.** A record that can't be read is skipped and counted. If the store works but the
  whole view can't be read, aigw starts with an empty view, logs a WARN, and its first save replaces what couldn't be
  read.
- **The UI says so.** The totals' panels say since when they count, a restart's banner says the totals were kept,
  and the charts leave the downtime blank instead of drawing zeros. The Status page's Store panel shows the last save,
  what's waiting, and failed saves.
- **Prometheus is unchanged:** its counters start from zero at every start, as counters do. Only the UI's totals
  carry over.
- **Starting over:** an admin's "Reset totals and history" on the Status page forgets the totals, the history and the
  finished requests, here and in the store, with aigw running. Deleting the store (with aigw stopped) does too, but also
  deletes the clients made in the web UI, their audit, the kept sessions and what clients spent. Turning `store.live`
  off leaves the kept view alone and unused.

## Sessions

With `store.sessions.enabled`, a restart no longer logs people out. A session is kept as the SHA-256 of its ID (the
cookie's value is never stored), its user and role, a fingerprint of the user's credentials as the config had them,
and when it was created and last used.

- **Written only at a clean shutdown**, after the server has stopped, and **taken out of the store as they're
  loaded**. The store holds sessions only while aigw is stopped, and nothing is written at login or logout, so a
  session that ended before the shutdown can never come back. A crash, or a store that's down at shutdown, loses the
  sessions, and people log in again, as they did after every restart before.
- **Dropped at startup** when they no longer hold: past their idle time or lifetime by the current settings, their
  user removed from the config, their role changed, or their user's password or tokens changed. So changing a
  leaked password and restarting still ends every session logged in with it.
- **What it costs:** a restart stops being a way to end every session. To end them all, restart once with
  `store.sessions.enabled` off (which deletes the kept sessions at startup), or change the user's credentials.

## Spending

With a store, clients' [spending limits](configuration.md#spending-limits) hold across restarts: aigw keeps what each
client spent, and counts on from there. Without one, limits work all the same, but a restart starts every client from
zero ([what that allows](operations.md#spending-limits)).

- **What's kept:** an amount per client, day and currency, and how many of its calls had an unknown cost. Weeks and
  months are sums of days, and the percentage used is worked out from the amounts and the limit as it is now. Every
  client's spending is kept, limited or not, so a limit given later counts what was spent before it.
- **Saved behind.** Every `store.spending.flush_interval` (1 s), the days that changed go in one transaction, as each
  day's totals; when nothing was spent, nothing is written, but for the deletions as a day begins. The gateway reads
  memory and never waits for the store. A crash loses at most one interval, and the last save runs at shutdown, once
  every request has ended.
- **A save that fails** loses nothing while aigw runs: the amounts stay in memory, limits go on holding, the next save
  tries again, and aigw checks the store at once. A store that has really failed is down, with all that means above;
  when it's back, aigw saves every day it has in memory again. What couldn't be saved by the time aigw stops is lost,
  with an ERROR.
- **Loaded before aigw listens.** If it can't be read, aigw stops with a CRITICAL line rather than starting every
  client from zero.
- **Kept only as long as it counts:** a day is deleted once no window can include it, after some five weeks at most.
  Deleting a client leaves its days until then, so making it again with the same name doesn't reset its limits.
- **Not reset with the live view:** an admin's "Reset totals and history" leaves spending alone. To let a client go on,
  raise its limit.
- **Turning `store.spending` off** deletes what was kept at the next start, and limits then count in memory only.
- **After a change of `limits.time_zone`,** the days already kept stay as they were, so for one day some spending can
  count towards the day beside it.

## Clients

With `store.clients.enabled`, a web UI user with `role: admin` makes, changes, disables and deletes API clients on the
Clients page (or through the UI's API, with the user's token). Each change is in force from the next request, without
a restart: it's validated, written to the store with its audit entry, and only then put in force. The store is the
record; aigw serves from the set in memory, so API requests never wait for the store.

- **Two sources.** The config file's clients are in force as always, read-only in the UI ("config file"). Clients
  made in the UI ("web UI") are kept in the store. Names, token hashes and Basic usernames are unique across both. A
  client's name can't be changed: it labels metrics, logs and the kept history.
- **Held back, never repaired.** At startup, a store client that no longer fits the file isn't loaded, and its
  credentials are refused: the file now defines a client of the same name (the file's wins: `file_defines`), or it names
  a backend the file no longer has, in its backends or one of its model patterns, say, or has a spending limit while the
  file turns costs off (`invalid`). Admins see why, and can fix it or delete it. Nothing is changed automatically: a
  backend list could end up empty, and an empty list must never mean "every backend"; a blocklist with a pattern dropped
  would let through what it named. `check-config` can't tell which clients a new file will hold back: the startup's WARN
  `a client in the store is held back` and `aigw_clients_held_back` do.
- **What a store client has:** a description; enabled or not (a disabled client's credentials are refused, counted as
  the auth result `disabled`); the backends it may use (or every one); the models it may use, as include and exclude
  patterns, up to `store.clients.max_model_patterns` ([restricting models](configuration.md#restricting-models)); a body
  limit up to `server.max_request_body`; usage in streams; whether it sees costs; its [spending
  limits](configuration.md#spending-limits); up to `store.clients.max_tokens` tokens, each with a label; and a Basic
  username and password; at least one credential. Content capture stays in the config file.
- **Credentials.** The admin types the token or password they want, or presses Generate: aigw makes a token as
  `aigw token` does, or a password of the same strength, and keeps nothing of it. Or the admin gives its hash
  (`sha256:…` from `aigw token`, `$argon2id$…` from `aigw hash`), so the secret never passes through the browser. A
  hash is read with the same parser authentication uses, so one auth couldn't check (not `sha256:` and 64 hex digits,
  not argon2id, a part missing, a parameter of 0) is refused, never stored. A password hash cut short at its end can
  still read as one, and then never matches: paste it whole. There's no minimum strength for a typed credential:
  choosing it is the admin's job, and since aigw doesn't throttle wrong guesses on the API, a generated one is the
  safe choice. Over plain HTTP a typed or generated credential crosses the network in clear: manage clients over
  HTTPS, or give hashes. aigw stores only hashes, and never shows, logs, traces or audits a credential. A password is
  hashed with argon2id under the same concurrency bound as password checks.
- **At once.** A new token works from the next request. Revoking a token, removing or replacing a password, and
  disabling or deleting a client apply from the next request too, a password checked a moment ago and cached
  included. So does a new spending limit: raising it lets a client that used up the old one go on. Requests already
  running finish.
- **Edits that would overwrite each other** are refused: a change to a client's settings, and its deletion, name the
  revision the admin read, and get a conflict if the client changed since. Adding or revoking a token and setting or
  removing the password apply to the client as it is.
- **While the store is down,** admins' changes are refused up front (`aigw_store_refused_total{surface="ui_action"}`),
  and when it's back, aigw reloads the clients before it serves again.
- **Turning `store.clients` off** takes every client made in the web UI out of force (their credentials are refused)
  without deleting them; turning it on again brings them back.

### Moving a client

- **From the file into the store:** make a store client with the file client's name and its credentials given as
  hashes copied from the file. It's held back as `file_defines`, which is what lets it share the file client's
  credentials (another client's are refused). Remove the client from the file and restart: the store's copy takes
  over, with no gap.
- **From the store into the file:** "Export as YAML" gives the client ready to paste under `clients:`, with its
  credentials' hashes. Paste it and restart: the file's copy wins, and the store's is held back until you delete it. The
  file has no description, token labels or disabled state, so an exported client is enabled once it's in the file, and
  its description and labels stay behind. Only clients made in the UI are exported: the UI never hands out a config-file
  client's hashes, and a store client held back under a file client's name exports its own. An export is written to the
  audit before it's answered, and refused while the store is down.

### The audit

Every change, every export, and every admin's change refused (invalid, a conflict, not found), is written to the store's
audit with when, who, how they were recognised (session or header), from which address, the action, the client, the
result and what changed: the fields' names, with the old and the new limits when a spending limit changed; a
credential's kind and whether it was given as a value or a hash, never the credential or its hash. A reset of the live
view is audited too. It's kept for `store.clients.audit_max_age` (a year), and admins see it on the Clients page. Each
change is also a NOTICE log line (`ui action`, component `ui`) and a count in `aigw_ui_actions_total`. A change refused
because the user isn't an admin is only logged and counted (`forbidden`), so no viewer can grow the audit without bound,
and so is one the store failed to write (`store_error`), which changed nothing.

The admin role can create API credentials: give it on purpose, to few people, with generated passwords.

## SQLite

```yaml
store:
  driver: sqlite
  sqlite:
    path: /var/lib/aigw/aigw.db
```

- **A volume.** The file must outlive the container: mount a volume at its directory. The image has an empty
  `/var/lib/aigw` owned by aigw's user (UID 65532), so a Docker named volume mounted there is writable as it is:
  `-v aigw-data:/var/lib/aigw`. A host directory mounted there must be writable by that user
  (`chown 65532:65532`). In Kubernetes, give the pod `securityContext.fsGroup: 65532`.
- **The directory must be writable.** SQLite keeps a `-wal` file beside the database. aigw creates the database file
  with mode 0600 if it's missing, but not its directory.
- **One aigw at a time.** aigw holds the file's lock for as long as it runs; a second aigw on the same file stops at
  once with "… is held by another aigw". A crashed aigw's lock goes with its process. In Kubernetes, run one replica:
  a Deployment with `replicas: 1` and `strategy: Recreate` (so the old pod lets go before the new one starts), or a
  StatefulSet.
- **Not on a network filesystem.** SQLite's locking isn't reliable on NFS or SMB, and aigw can't tell it's on one.
  Use a local disk, or a block volume.
- **Durable writes.** The store runs in WAL mode with `synchronous=FULL`: a write aigw has confirmed survives a power
  loss.
- Nothing else can open the file while aigw runs, not even to read it.

## Upgrades and rollbacks

A new aigw may need a newer schema. It migrates the store when it opens it, and before migrating an existing SQLite
store it copies it to `<path>.before-v<N>` (mode 0600), N being the version it migrates to. Only the newest copy is
kept.

An aigw older than the store's schema refuses to open it, and says which release migrated it. To go back to an older
aigw after an upgrade that migrated the store, stop aigw and put the copy back:

```sh
mv /var/lib/aigw/aigw.db.before-v<N> /var/lib/aigw/aigw.db
rm -f /var/lib/aigw/aigw.db-wal
```

Anything written to the store since the upgrade is then lost. A new store is created at the current schema, with no
copy: copies are made only when an existing store is migrated.

**Going back to 0.4.0** means its schema, version 4: version 5 added clients' spending limits and what clients spent.
Remove `limits` (at the top and from `clients`) and `store.spending` from the config, which 0.4.0 refuses as unknown
keys, and put back the copy `<path>.before-v5`, as above; clients made in the web UI since the upgrade, and changes to
them, are lost with it. No client has a spending limit then.

**Going back to 0.3.0** means its schema, version 3: version 4 added the clients' model patterns. After an upgrade
straight from 0.3.0, the copy to put back is `<path>.before-v5`; after one by way of 0.4.0, it was
`<path>.before-v4`, which the next migration's copy replaced, so it's there only if you saved it.

**Going back to 0.2.0**, which has no store: export the clients made in the web UI into the file first, remove the
`store` block, `telemetry.traces.store`, `logging.levels.store` and every `role: admin`, and keep at least one client
in the file, as 0.2.0 refuses all of them. The store file can stay for a later upgrade.

## Backups

- **Stop and copy:** with aigw stopped, copy the database file (and its `-wal` file, if there is one).
- **Volume snapshots,** where your platform takes them: a snapshot of a running aigw's volume is as safe as a power
  loss, which SQLite in WAL mode survives.
- The copy taken before each migration (above).

A copy put back has clients' spending as it was when the copy was made: what they spent since no longer counts against
their limits.

## What the store holds

| What | Personal data | Kept for |
|---|---|---|
| The store's bookkeeping: its ID, when it was created, the last health check, the migrations applied and by which aigw version | None | The store's life |
| With `store.live`: finished requests, as the web UI shows them: client name, client address and user agent (left out with `store.live.client_details: false`), model, backend, outcome, timings, tokens, cost, trace ID. No prompts or outputs | Client addresses and user agents, in many jurisdictions | At most `store.live.max_age` (7 days), and only the last `ui.recent_requests`, whatever the instance |
| With `store.live`: totals and history slots by gateway, backend, client, model and alias | None beyond client names | Totals until reset; slots for `ui.history.window` |
| With `store.sessions`: sessions as hashes, with their UI user's name | UI user names | Only while aigw is stopped |
| With `store.clients`: clients made in the web UI, their tokens' SHA-256 and passwords' argon2id hashes, who made and changed them | UI user names | Until deleted |
| Unless `store.spending` is off: what each client spent, by day and currency, and its number of calls of unknown cost | None beyond client names; for a client that's one person's, how much they used it each day | Until no limit can count the day, some five weeks at most |
| The audit of changes to clients, refused changes, exports and resets of the live view: who, when, from which address, what | UI user names and client addresses | `store.clients.audit_max_age` (a year) |

No secrets: never a token, password or session ID. Encryption at rest is the volume's job: the file isn't encrypted,
so give the volume, and its backups, the protection the data in it needs.

## Watching it

- **Metrics:** `aigw_store_operations_total` and `aigw_store_operation_duration_seconds` (opening it, its checks, and
  every read and write of the live view, sessions, clients, audit and spending), `aigw_store_outages_total`,
  `aigw_store_down_seconds_total`, `aigw_store_refused_total`, `aigw_store_size_bytes` ([metrics](metrics.md#store)).
  There's no "store up" gauge: while the store is down `/metrics` refuses, and the failing scrape is the signal.
- **Alerts:** the shipped rules have `AigwDown` (aigw's scrape failing, whatever the reason), `AigwStoreOutage` (the
  store went down in the last hour), `AigwLiveViewNotSaved` (with `store.live`, no save for a while) and
  `AigwSpendingNotSaved` (what clients spent hasn't been saved for 5 minutes), besides `AigwErrorsLogged`, which the
  outage's ERROR line trips once scrapes work again.
- **Logs:** component `store`. NOTICE when it's opened, when it's copied before migrating, and when it's back; INFO per
  migration; WARN when other users can read its file; ERROR when it goes down, with the error; CRITICAL when it can't be
  opened at startup. The clients made in the web UI log under component `ui`: each admin's action (NOTICE `ui action`),
  each client held back as it's loaded (WARN), and a reload when the store comes back. What clients spent logs under
  component `gateway`: INFO `client spending loaded`, WARN when saving it starts failing, NOTICE when it works again.
- **The web UI:** the Status page's Store panel shows its driver, schema version, state, last check, size and
  operations, and every page shows a banner while it's down.
- **Traces:** `telemetry.traces.store` traces the store's work that no traced request caused: opening it, its checks,
  the live view's saves and restore, sessions kept and restored, clients loaded, what they spent loaded and saved, the
  audit's pruning, and admins' changes unless `telemetry.traces.ui` traces their requests. Each is a CLIENT span
  `store <operation>` with no SQL and no values ([tracing](tracing.md)).

## Probes and orchestrators

`/healthz` failing while the store is down makes an orchestrator restart aigw, and a restart while the store can't be
opened stops at startup, so the restarts and their backoff make the outage plain. To keep a blip of a second or two
from restarting aigw, give the liveness probe a few failures' grace, for example `periodSeconds: 10` and
`failureThreshold: 3`.
