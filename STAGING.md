# Staging

A second bot on real Telegram, for trying a branch before it reaches production. It runs as
its own Portainer stack, `mensa-staging`, from `docker-stack.staging.yml`. It shares no
state with production: its own bot token, Postgres, volume and networks.

Membership is checked against `mock-mensa-api`, never the real Mensa API. Register test
accounts with the fake members in `MOCK_MEMBERS` (by default `mario.rossi@mensa.it` /
`12345`, active, and `anna.bianchi@mensa.it` / `67890`, expired). The mock approves the
request itself after `MOCK_CALLBACK_DELAY`, as the Mensa app would.

## Deploying a branch

```sh
gh workflow run staging.yml --ref <branch>
```

or Actions → "Deploy staging" → Run workflow. It runs the tests, publishes
`ghcr.io/mensa-italia/mensa-telegram-bot:sha-<commit>` and calls the Portainer webhook of
the staging bot service with `?tag=sha-<commit>`. The mock goes to the same package as
`mock-sha-<commit>` and `mock-staging`. Only one branch is live at a time: the
last one deployed.

**Updating the stack itself** (Env changes, the stack file) redeploys the bot with
`STAGING_BOT_TAG` from the Env, which is whatever was set when the stack was last edited,
not the last branch deployed. Run the workflow again afterwards.

## Test chats

- A supergroup and a private channel with an invite link that requires approval.
- The staging bot is admin in both, with "Add members / invite users" and "Ban users".
- A second Telegram account to play the unregistered user.

## Settings (stack Env in Portainer)

| Variable | Default | |
|---|---|---|
| `STAGING_BOT_TAG` | — | `sha-<commit>` of the image to run on a stack update |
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
4. Create the stack `mensa-staging` in Portainer from git (`main`, `docker-stack.staging.yml`)
   with no automatic updates, and the Env above (`STAGING_BOT_TAG` = the tag from step 2).
5. Create a webhook on the service `mensa-staging_mensa-bot`, with no registry (images are
   public, and a pull with expired credentials is what made production run stale images),
   and save its URL as the repository secret `PORTAINER_STAGING_WEBHOOK`.
