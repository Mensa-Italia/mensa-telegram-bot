# Staging

A second bot on real Telegram, for trying a branch before it reaches production. It runs as
its own Portainer stack, `mensa-staging`, from `docker-stack.staging.yml`. It shares no
state with production: its own bot token, Postgres, volume and networks.

It also runs a STAGING build of the admin panel at
<https://telegrambot-staging.svc.mensa.it/admin>, with an extra **Mock Mensa** page.

Membership is checked against `mock-mensa-api`, never the real Mensa API. Register test
accounts with the fake members in `MOCK_MEMBERS` (by default `mario.rossi@mensa.it` /
`12345`, active, and `anna.bianchi@mensa.it` / `67890`, expired). The mock approves the
request itself after `MOCK_CALLBACK_DELAY`, as the Mensa app would.

## Deploying a branch

```sh
gh workflow run staging.yml --ref <branch>
```

or Actions → "Deploy staging" → Run workflow. It runs the tests, publishes three images for
the commit (`mensa-telegram-bot:sha-…`, `mensa-telegram-bot:mock-sha-…`,
`mensa-telegram-bot-admin:staging-sha-…`) and calls the stack's Portainer webhook with
`?STAGING_SHA=<commit>`, which redeploys every service on that commit. Only one branch is
live at a time: the last one deployed.

**Updating the stack by hand** (Env changes) redeploys it with `STAGING_SHA` from the Env,
which is whatever was set when the stack was last edited. Run the workflow again afterwards.

## Mock Mensa page (staging only)

In the staging panel, **Mock Mensa** drives the fake API:

- **Expire / Reactivate** a member: what the bot sees when a membership lapses. The next
  cleanup sweep (hourly here) removes an expired member from the groups.
- **Remove** a member: the API stops knowing their number.
- **Add or replace** a member.
- **Mensa app answer**: `auto`, `reject` or `manual`; in manual, pending registrations wait
  in the page for Approve or Reject.
- **Accept anyone**: any email and number counts as an active member.

Changes live in the mock's memory: a restart goes back to `MOCK_MEMBERS`.

**Why this cannot reach production.** The page lives in files built only with
`-tags staging` (`admin-panel/internal/web/staging_on.go`, `staging/`, `internal/mockapi/`).
The production image is built without tags, so that code is not in its binary; CI builds the
production binary and fails if any of the page's strings are in it. A staging image deployed
to production anyway refuses to start without `STAGING=true` and `MOCK_API_URL`.

## Test chats

- A supergroup and a private channel with an invite link that requires approval.
- The staging bot is admin in both, with "Add members / invite users" and "Ban users".
- A second Telegram account to play the unregistered user.

## Settings (stack Env in Portainer)

| Variable | Default | |
|---|---|---|
| `STAGING_SHA` | — | full commit to run on a manual stack update; the workflow overrides it |
| `TG_API_ID` | — | same as production |
| `MENSA_DB_NODE` | — | `runner` |
| `ADMIN_TELEGRAM_IDS` | empty | who gets admin alerts and hidden commands |
| `JOIN_GATE_MODE` | `enforce` | |
| `CLEANUP_DRY_RUN` | `false` | the sweep removes expired test members for real |
| `CLEANUP_INTERVAL_HOURS` | `1` | |
| `MOCK_APPROVE_MODE` | `auto` | `auto`, `reject` or `manual` |
| `MOCK_MEMBERS` | two members | `email:number:name:active\|expired,…` |
| `MOCK_ACCEPT_ANY` | `false` | `true` accepts any email/number as an active member |

## Setting it up (once)

1. Create the staging bot with @BotFather. Never reuse the production token: two pollers
   on one token kick each other out forever.
2. Merge this file and `.github/workflows/staging.yml` to main (GitHub only runs a manual
   workflow that exists on the default branch), then run the workflow once. With no webhook
   secret yet it only publishes the images.
3. Create the secrets `mensa_staging_bot_token` and `mensa_staging_db_password`: in
   Portainer (Secrets → Add secret, the value in plain text with "Encode secret" ON), or on a
   Swarm manager with `printf '%s' '<value>' | docker secret create <name> -` (never `echo`).
   Also `mensa_staging_admin_db_password`, for the panel's Postgres role.
4. Create the stack `mensa-staging` in Portainer from git (`main`, `docker-stack.staging.yml`)
   with automatic updates by **webhook** (not polling), and the Env above (`STAGING_SHA` =
   the commit from step 2). Save the webhook URL as the repository secret
   `PORTAINER_STAGING_WEBHOOK`.
5. Once the bot has started (it creates the tables), create the panel's role in the staging
   Postgres: `admin-panel/db/role.sql`, with the password from
   `mensa_staging_admin_db_password`.
6. Every admin presses Start on the staging bot once, or the sign-in link cannot reach them.
