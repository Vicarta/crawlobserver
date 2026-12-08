# Server Runbook Draft

## Purpose

Operational notes for the first CrawlObserver server deployment. Update this file with actual server values during Phase 1 execution.

## Server SSH

Use the configured `crawlobsrv-server` alias over the tailnet and the existing
1Password SSH Agent. Verify effective configuration and the expected host key
before connecting; do not export private keys.

```bash
ssh -G crawlobsrv-server
ssh crawlobsrv-server
```

## Deployment Mode

- Runtime is Docker Compose.
- App plus ClickHouse are managed by `deploy/docker-compose.yml`.
- App host binding is loopback-only: `127.0.0.1:8899`.
- ClickHouse has no public host-published ports.
- Remote access to the UI/API is Tailscale-only.

## Server Verification Commands

Run production commands on the deployment host, not on the local workstation.

```bash
cd deploy
sudo docker compose build app
sudo docker compose --profile tools run --rm migrate
sudo docker compose up -d app
```

## Server Values To Fill

| Item | Value |
|------|-------|
| SSH alias | `crawlobsrv-server` |
| OS version | Ubuntu 22.04 |
| Service user | crawlobsrv |
| Install directory | /opt/crawlobserver |
| Access layer | Tailscale Serve only |
| Config path | /opt/crawlobserver/app/deploy/config.yaml |
| Compose env path | /opt/crawlobserver/app/deploy/.env |
| App state path | /opt/crawlobserver/app/deploy/state |
| App backup path | /opt/crawlobserver/app/deploy/backups |
| ClickHouse data path | Docker volume `deploy_clickhouse_data` |
| SQL backup archives | `/opt/crawlobserver/app/deploy/backups` |

## Backup And Restore Gate

The Compose `serve` process uses SQL backups of the ClickHouse database plus
SQLite and application configuration. Use a new **manual SQL backup** for
migrations; scheduled backups may omit data separately held in critical exports.
The archive and copies of the Compose configuration contain credentials. Keep
them under an owner-only directory and do not print their contents.

```bash
cd /opt/crawlobserver/app
sudo -n env CHECK_ONLY=1 FORCE=0 ./deploy/restart-app-safe.sh
sudo -n docker inspect --format '{{.Id}} {{.Image}} {{.Config.Image}}' crawlobserver-app
sudo -n docker inspect --format '{{.Id}} {{.State.Health.Status}}' crawlobserver-clickhouse
umask 077
# ADMIN_CURL_CONFIG is an existing mode-0600 curl config holding authentication.
backup_name=$(curl --fail-with-body -sS --config "$ADMIN_CURL_CONFIG" -X POST \
  http://127.0.0.1:8899/api/backups | jq -er '.filename | select(test("^backup-[A-Za-z0-9._-]+[.]tar[.]gz$"))')
gzip -t "deploy/backups/$backup_name"
tar -tzf "deploy/backups/$backup_name" | awk '/^(schema.sql|metadata.json|crawlobserver.db|config.yaml)$/ {print}'
sha256sum "deploy/backups/$backup_name"
```

Stop if any command fails, a crawl is active, or the archive lacks schema,
metadata, or database files. Preserve `.env`, the current image identity and
the backup checksum in the authorized private recovery location. A successful
gzip test is not a restore test.

Restore only in an isolated rehearsal app and ClickHouse with new volumes, the
same ClickHouse version, and no production connection or credentials. Put the
verified archive in the rehearsal app's backup directory. Use the separately
authenticated, loopback-only rehearsal service (example port `18899`):

```bash
test "${RESTORE_URL:?}" = http://127.0.0.1:18899
jq -nc --arg filename "$backup_name" '{filename:$filename}' | \
  curl --fail-with-body -sS --config "$REHEARSAL_ADMIN_CURL_CONFIG" \
  -H 'Content-Type: application/json' --data-binary @- "$RESTORE_URL/api/backups/restore" | \
  jq -e '.status == "restored"'
curl -fsS "$RESTORE_URL/api/health"
```

Verify sample session/page/quality and sitemap evidence counts in the restored
database. Never point `/api/backups/restore` at production as a rollout smoke
test: the restore truncates target tables. The disposable fixture exercise is
`CH_TEST_HTTP_URL=http://127.0.0.1:18129 go test -tags integration ./internal/backup -run TestSitemapSQLBackupRestoreRehearsal`.

Run the Phase 26 shadow from the exact candidate checkout with `CH_HOST`,
`CH_PORT`, `CH_DATABASE`, `CH_USER`, and `CH_PASSWORD` supplied to the process
by the approved private connection. Use only explicit session UUIDs; repeat
`--session` for full, sitemap-only, Delta, Current Snapshot, partial, valid-empty,
and legacy fixtures. The command does not bootstrap or repair data.

```bash
go run ./cmd/sitemap-audit-shadow --session "$FULL_SESSION_ID" \
  --session "$DELTA_SESSION_ID" --session "$CURRENT_SESSION_ID" \
  --session "$SITEMAP_ONLY_SESSION_ID" --session "$PARTIAL_SESSION_ID" \
  --session "$EMPTY_SESSION_ID" --session "$LEGACY_SESSION_ID"
```

Require exit code zero, `read_only: true`, reconciled bucket totals and trusted
coverage only when justified. Document normalized/legacy differences instead
of expecting equality. Do not substitute a new production crawl to create a
missing fixture without separate authorization.

## Compose Commands

`crawlobsrv` has sudo, but is not in the Docker socket group. Use `sudo docker compose` on the server.

```bash
cd /opt/crawlobserver/app/deploy
sudo docker compose ps
sudo docker compose logs -f app
sudo docker compose restart app
sudo docker compose --profile tools run --rm migrate
```

## Controlled App-Only Rollout

For a CrawlObserver code change, do not restart the whole Compose stack.
Phase 26 requires a separate backup/rehearsal/shadow approval before a rollout
approval. Rehearse the additive migration and read-only shadow checks on
explicit session IDs before publishing the new app. The `serve` process applies
schema migrations at startup; do not run a second database writer against it.

```bash
cd /opt/crawlobserver/app
sudo -n env CHECK_ONLY=1 FORCE=0 ./deploy/restart-app-safe.sh
sudo -n docker compose --env-file deploy/.env -f deploy/docker-compose.yml build app
sudo -n env CHECK_ONLY=1 FORCE=0 ./deploy/restart-app-safe.sh
sudo -n env FORCE=0 RUN_MIGRATIONS=0 ./deploy/deploy-app.sh "$APP_IMAGE"
curl -fsS http://127.0.0.1:8899/api/health
sudo -n docker compose --env-file deploy/.env -f deploy/docker-compose.yml ps
sudo -n docker inspect --format '{{.Id}} {{.State.Health.Status}}' crawlobserver-clickhouse
sudo -n docker compose --env-file deploy/.env -f deploy/docker-compose.yml logs --tail 100 app
```

Verify ClickHouse `SELECT 1` with the configured server-side credentials without
printing them, and require the same ClickHouse container identity. If checks fail,
run the no-force gate again before `sudo -n ./deploy/rollback-app.sh "$OLD_APP_IMAGE"`.
Do not roll back ClickHouse or rewrite production sessions to roll back the app.

For sitemap-refresh changes, stop deployment and roll back the previous app image/configuration if the build, migration, health check, or authenticated Delta Preview fails. After a successful rollout, inspect Delta Preview for each project without starting a crawl or deleting data. A normal healthy response is `sitemap_refresh.mode=fresh`; `skipped`, `snapshot_fallback`, incomplete traversal, or unexpectedly tiny/zero fresh counts require investigation before running Daily Delta.

## Tailscale Checks

```bash
tailscale status
tailscale ip -4
tailscale serve status
sudo ss -ltnp | grep -E '(:8899|:9000|:8123)' || true
```

Expected:

- `:8899` appears only as `127.0.0.1:8899` on the host.
- Tailscale also listens on tailnet IP `100.102.131.83:8899`.
- `:9000` and `:8123` do not appear as public host listeners.
- Tailscale Serve is active for `http://127.0.0.1:8899`.

## Deployment Status

- 2026-05-29: Docker image built on server.
- 2026-05-29: ClickHouse migrations completed.
- 2026-05-29: App started through Docker Compose.
- 2026-05-29: Tailscale Serve enabled for `http://127.0.0.1:8899`.
- 2026-05-29: Public checks for `37.27.185.220:8899`, `:8123`, and `:9000` timed out.
- 2026-05-29: JS rendering fixed by baking Alpine Chromium into the app image and setting `CRAWLOBSERVER_CHROME_BIN=/usr/bin/chromium-browser`.
