# Pin Glide Compose deployment

This directory deploys one Pin Glide release from published images. The host runs Docker Compose and pulls all images from GHCR.

## Prerequisites

- Docker Engine and Compose v2 with `up --wait` and `config --format json`
- Bash, `jq`, `flock`, `awk`, `sed`, `grep`, `mktemp`, `date`, `ln`, `mv`, and `rm`
- A GitHub personal access token (classic) with `read:packages`

```sh
docker login ghcr.io -u your_github_user
```

## Prepare the host

```sh
mkdir -p /srv/pin-glide-service
cp deploy/compose/docker-compose.yml /srv/pin-glide-service/docker-compose.yml
cp deploy/compose/.env.example /srv/pin-glide-service/.env
cp install.sh /srv/pin-glide-service/install.sh
chmod 700 /srv/pin-glide-service/install.sh
chmod 600 /srv/pin-glide-service/.env
cd /srv/pin-glide-service
```

## Configure `.env`

- `COMPOSE_PROJECT_NAME`: stable installation name. Do not change it after the first deployment.
- `RELEASE`: target version as literal `X.Y.Z`, without `v`.
- `POSTGRES_USER`: PostgreSQL login. Keep it URL-safe.
- `POSTGRES_PASSWORD`: long random URL-safe password. Do not change it on an existing volume without rotating the database credentials separately.
- `WECHAT_APP_ID`, `WECHAT_APP_SECRET`: optional WeChat pair.
- `QQ_APP_ID`, `QQ_APP_KEY`: optional QQ pair.
- `BAILIAN_API_KEY`: required parent key for the approved Bailian Workspace.
- `PIN_GLIDE_SNAPSHOT_PATH`: existing host directory for automatic snapshots.
- `PIN_GLIDE_SNAPSHOT_TIME`: daily snapshot time in host-local `HH:MM`.
- `PIN_GLIDE_SNAPSHOT_KEEP`: number of completed snapshots to retain.

`RELEASE=0.1.0` maps to image tags `:0.1.0`. Both application images must exist before deployment.

## Connect Sender sign-in to Casdoor

Use a separately deployed Casdoor OSS v4.34.0 instance with a stable HTTPS issuer. In the `buddylabs` Organization, configure the shared `pin-glide` Application and register the Sender's callback URI. Keep Casdoor provisioning, signing keys, backups and upgrades in the Casdoor deployment.

- Set `CASDOOR_ISSUER` to the exact issuer in the Application's discovery document.
- Set `CASDOOR_ORGANIZATION` to the Organization name and `CASDOOR_CLIENT_ID` to the Application's client ID.
- Set `CASDOOR_CLIENT_SECRET_FILE` and `CASDOOR_WEBHOOK_SECRET_FILE` to absolute paths to two separate host files. Keep the contents outside `.env`. Restrict read access to operators and the API container user (UID/GID 65532). Compose mounts both files read-only under `/run/secrets` in the API container.
- To rotate either secret, update it in Casdoor and replace only the corresponding host file. Recreate the API container to pick up a replaced file with `docker compose up -d --no-deps --force-recreate api`. Installer backups and restores cover `.env` (including file paths) and the Pin Glide database. The secret files have their own lifecycle.

With the public settings configured, send a bodyless `POST /v2/auth/login/init` to the trusted Service. Service checks the Application discovery document and its advertised Application JWKS over HTTPS, then returns a distinct five-minute challenge on each successful call. Sender checks the discovery issuer, starts the browser flow with the nonce and S256 PKCE, validates its callback and state, and exchanges the code without a client secret. [Casdoor OIDC client documentation](https://casdoor.ai/docs/how-to-connect/oidc-client/)

Send the ID token to `POST /v2/auth/login/complete` with the challenge's `contextId` and a `deviceName` of 1 to 64 Unicode characters after trimming. Include a saved `senderId` to restore that installation. Service uses the mounted Application client secret to confirm that the token's subject is active in the configured Organization. Save the returned Account ID, Sender ID and credential bundle. Start a new login if the response is lost.

For a live development browser test, point a separate Compose installation at an isolated Casdoor instance. The local snapshot workflow (`make dev`) clears inherited provider settings.

Monitor Casdoor reachability and signing keys through the login-init response and the API's `casdoor login integration failed` diagnostic. Login initialization and completion return a sanitized 503 when an integration check is inconclusive. The API's health and Compose readiness depend on the Pin Glide database. An installation can leave the Casdoor settings empty until it enables Sender browser sign-in.

## Receive Casdoor Account lifecycle notifications

Configure the Casdoor Webhook to send JSON to the Service’s public HTTPS origin at `POST /v2/webhooks/casdoor`. Set `X-Casdoor-Webhook-Secret` to the value in `CASDOOR_WEBHOOK_SECRET_FILE`. In the isolated development deployment, use the destination and settings from the operator handoff. [Casdoor development handoff](https://github.com/BuddyLabsCo/pin-glide-service/issues/124#issuecomment-7861827474)

Enable `Single organization only` for the configured Organization. Subscribe to `forbid-user`, `unforbid-user`, `update-user` and `delete-user`. Set the Object fields to `id`, `owner`, `isForbidden` and `isDeleted`. Keep extended user data disabled. Casdoor can send records without a user UUID, so inspect failures before assuming the Service observed a change. [Casdoor Webhook configuration](https://casdoor.ai/docs/webhooks/overview/)

- **200** means the Service reconciled current Account status or recognized a completed delivery. The Service retains the completed record digest for seven days.
- **503** means the Service could not complete processing. Leave automatic retries enabled in Casdoor. An inconclusive status lookup leaves Account access intact.
- **422** means the record could not be processed, for example because it lacked a stable user UUID or audit record identifier. For an unidentifiable event, the Service logs its request ID for investigation and leaves Account access intact.
- **401** means the secret or Organization did not match. Verify the header, configured secret file and Organization filter.

Open **Webhook Events** in Casdoor to inspect the last response and deliveries marked **Failed** after retries are exhausted. Use the response request ID to find the corresponding API log. Casdoor tracks attempts and terminal failures. The Service stores completed record digests and timestamps.

## Initial deployment

```sh
mkdir -p /path/to/pin-glide-snapshots
./install.sh --version 0.1.0 --prep --initial-install
./install.sh --version 0.1.0 --initial-deploy
```

This pulls both release images, starts PostgreSQL, runs the migration, starts the API, and waits for health. It does not reset an existing database or volume.

## Upgrade or redeploy

Before the first upgrade containing issue #109, [prepare explicit Sender device names](../../docs/upgrades/issue-109-sender-names.md) and update Sender clients. Keep application writers stopped through backfill and migration. Unprepared registrations stop the upgrade; the service does not invent names.

Copy the new `docker-compose.yml` and `install.sh` into the deployment directory, keeping `.env`:

```sh
cp /path/to/new/docker-compose.yml ./docker-compose.yml
cp /path/to/new/install.sh ./install.sh
chmod 700 ./install.sh
```

Then run:

```sh
./install.sh --version 1.0.1 --prep
./install.sh --version 1.0.1 --full-release
```

`--prep` checks the recorded Database Release, rejects downgrades, backs up `.env`, and creates `attempt-1.0.1.json`.

`--full-release` runs in a fixed order:

1. Pull the API and database-tools images.
2. Stop the API, pause scheduled jobs, and wait for running jobs to finish.
3. Create a stopped-writer recovery backup.
4. Run the migration.
5. Start the API and restore the previous scheduled-job state.

Equal-version redeployment is allowed.

## Verify the deployment

```sh
docker compose exec -T api wget -q -O - http://127.0.0.1:8080/health
docker compose exec -T postgres psql -U "$POSTGRES_USER" -d pin_glide -c \
  "SELECT release_version FROM release.release_deploy_history ORDER BY id DESC LIMIT 1"
docker compose exec -T postgres psql -U "$POSTGRES_USER" -d pin_glide -c \
  "SELECT jobname, schedule, active FROM cron.job ORDER BY jobname"
```

## Backups and cancellation

Create a manual backup:

```sh
./install.sh --version 1.0.1 --backup
```

Cancel an attempt before its migration succeeds:

```sh
./install.sh --version 1.0.1 --cancel
```

Cancellation restores `.env.bak`, pulls the previous images, restores `backup-1.0.1.dump` if migration started, and restarts the previous release. Cancellation is forbidden after migration succeeds.

`backup-X.Y.Z.dump` and `.env.bak` stay beside the Compose file. The installer never deletes them.

## Manual release actions

```sh
./install.sh --version 1.0.1 --pull
./install.sh --version 1.0.1 --stop-api
./install.sh --version 1.0.1 --migrate
./install.sh --version 1.0.1 --start-api
```

Use these in the same order as `--full-release`.

## Migration failure

The migration container is retained after failure. Inspect it before retrying:

```sh
docker logs pin-glide-service-db-tools
docker inspect --format '{{json .State}}' pin-glide-service-db-tools
jq . attempt-1.0.1.json
```

After confirming a failed, exited container, remove it and retry:

```sh
docker rm pin-glide-service-db-tools
./install.sh --version 1.0.1 --migrate
```

Migrations may commit partially. A failed migration does not mean the database is unchanged.

## Scheduled cleanup and snapshots

The API stop step holds all pg_cron jobs and waits up to 60 seconds for running SQL to finish. A job that does not stop blocks the release.

The packaged `pin-glide-retention-cleanup` job runs daily at 19:00 UTC. Retention covers Delivery records, credentials, refresh operations, login contexts, Pairing Sessions, diagnostics, schema audits, and cron history. Configuration, authority, and release ledgers are not deleted by scheduled cleanup.

Automatic development snapshots:

```sh
./install.sh --enable-auto-snapshot
./install.sh --make-snapshot
./install.sh --disable-auto-snapshot
```

Snapshots are development data, not recovery backups. Recovery uses `backup-X.Y.Z.dump`.

## Installer reference

```sh
./install.sh --help
./install.sh --version 1.0.1
```

| Action | Operation |
| --- | --- |
| `--prep` | Prepare a release |
| `--backup` | Back up the database |
| `--pull` | Pull release images |
| `--stop-api` | Stop the API and hold scheduled work |
| `--migrate` | Run the migration |
| `--start-api` | Start the API |
| `--full-release` | Run the complete update |
| `--cancel` | Cancel before migration succeeds |
| `--initial-deploy` | Run the first deployment |
| `--enable-auto-snapshot` | Enable the daily snapshot |
| `--disable-auto-snapshot` | Disable the daily snapshot |
