# The store

aigw can keep state across restarts in a store. It's optional: without `store.driver`, aigw has no store and is as
stateless as it always was, and every feature works as before. SQLite is the first store; others can follow behind
the same interfaces ([architecture](architecture.md#the-store)).

This release opens, migrates, watches and closes the store, but keeps nothing in it yet beyond its own bookkeeping.
Later releases add what does: the web UI's view across restarts, then clients made in the web UI.

## What configuring a store means

**aigw runs only while its store works.** The store may hold configuration that stops something from happening (a
disabled client, a revoked token), so aigw never serves without it:

- **At startup**, aigw opens the store before anything listens. If it can't (the file can't be created, another aigw
  holds it, its schema is newer than this aigw knows), aigw stops with a CRITICAL line saying what failed and what to
  change.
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

## SQLite

```yaml
store:
  driver: sqlite
  sqlite:
    path: /var/lib/aigw/aigw.db
```

- **A volume.** The file must outlive the container: mount a volume at its directory. The image has an empty
  `/var/lib/aigw` owned by aigw's user (UID 65532), so a Docker named volume mounted there is writable as it is:
  `-v aigw-data:/var/lib/aigw`. In Kubernetes, give the pod `securityContext.fsGroup: 65532`.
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
mv /var/lib/aigw/aigw.db.before-v2 /var/lib/aigw/aigw.db
rm -f /var/lib/aigw/aigw.db-wal
```

Anything written to the store since the upgrade is then lost.

## Backups

- **Stop and copy:** with aigw stopped, copy the database file (and its `-wal` file, if there is one).
- **Volume snapshots,** where your platform takes them: a snapshot of a running aigw's volume is as safe as a power
  loss, which SQLite in WAL mode survives.
- The copy taken before each migration (above).

## What the store holds

This release keeps only the store's own bookkeeping: a random store ID, when the store was created, the time of the
last health check, and which migrations ran, when, and from which aigw version. No personal data and no secrets.

Later releases list what they add here, with how long each is kept. Encryption at rest is the volume's job: the file
isn't encrypted, so give the volume, and its backups, the protection the data in it needs.

## Watching it

- **Metrics:** `aigw_store_operations_total` and `aigw_store_operation_duration_seconds` (open, migrate, backup,
  ping), `aigw_store_outages_total`, `aigw_store_down_seconds_total`, `aigw_store_refused_total`,
  `aigw_store_size_bytes` ([metrics](metrics.md#store)). There's no "store up" gauge: while the store is down
  `/metrics` refuses, and the failing scrape is the signal.
- **Alerts:** the shipped rules have `AigwDown` (aigw's scrape failing, whatever the reason) and `AigwStoreOutage`
  (the store went down in the last hour), besides `AigwErrorsLogged`, which the outage's ERROR line trips once
  scrapes work again.
- **Logs:** component `store`. NOTICE when it's opened and when it's back; INFO per migration; ERROR when it goes
  down, with the error; CRITICAL when it can't be opened at startup.
- **The web UI:** the Status page's Store panel shows its driver, schema version, state, last check, size and
  operations, and every page shows a banner while it's down.
- **Traces:** `telemetry.traces.store` traces the store's background work (opening it, health checks), as
  `store <operation>` spans with no SQL and no values.

## Probes and orchestrators

`/healthz` failing while the store is down makes an orchestrator restart aigw, and a restart while the store can't be
opened stops at startup, so the restarts and their backoff make the outage plain. To keep a blip of a second or two
from restarting aigw, give the liveness probe a few failures' grace, for example `periodSeconds: 10` and
`failureThreshold: 3`.
