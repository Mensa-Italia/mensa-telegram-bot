# Admin panel

The web admin panel for the Mensa Italia Telegram bot. It is a **separate service** with its
own Go module, image, container and Swarm stack. It imports nothing from `mensa-bot-refactor/`.
Either one can crash, be redeployed or be removed without touching the other.

| Shared with the bot | How the panel uses it | Why that cannot hurt the bot |
| --- | --- | --- |
| Postgres | Reads aggregates from the bot's tables. Its own tables live in the `admin_panel` schema. | It connects as its own role, which Postgres limits to `SELECT` on the few columns it needs: no personal data, no writes, no DDL (`db/role.sql`). The pool is capped at 4 connections, every statement has a 5s timeout, and plain `SELECT`s never block writes. |
| Bot token | `sendMessage` only, for sign-in links. | Telegram allows one *update consumer* per token, and that is the bot. Sending does not compete with polling. Sign-in requests are rate-limited (1 per ID per minute, 10 per minute overall). |
| `ADMIN_TELEGRAM_IDS` | Who may sign in. | Read-only, same value as the bot. |
| Traefik host | Routes only `/admin`. | It is a separate router. Every other path still goes to the bot, unchanged. |

## What it does (so far)

- **Sign-in without passwords.** Enter your Telegram ID, and if it is in `ADMIN_TELEGRAM_IDS` the bot account DMs you a one-time link (10 minutes, single use). The link opens a page with a button. The token is only consumed by the button's POST, so link previews cannot burn it. You then get a 12h session (HttpOnly, Secure, SameSite=Strict cookie). The admin list is checked again on every request. Only SHA-256 hashes of tokens are stored.
- **Dashboard** of aggregated figures, refreshed every 15s: members (Italian / international, by language), groups and their member counts, buffered join requests, removals still owed after `/elimina`, and members never synced or in no group.

## Try it locally

You need Docker. No compose is required, and you need neither a bot nor the real database.

```sh
./dev/up.sh        # then open http://localhost:8081/admin
./dev/down.sh      # remove everything
```

This starts Postgres with the bot's **real** schema and about 640 fake members, plus the production role. The panel connects as that role.

- Without `BOT_TOKEN`, the sign-in link is printed in the panel's logs (`docker logs mensa-admin-dev-panel`). On the login page enter `111`.
- To receive the link on Telegram, use your own ID and a bot whose Start you have pressed: `BOT_TOKEN=... ADMIN_TELEGRAM_IDS=<your id> ./dev/up.sh`.

## Tests

```sh
go test -race ./...    # needs Docker (testcontainers); DB tests skip without it
```

They load `testdata/bot_schema.sql`, which is the bot's real schema dumped from its own AutoMigrate (`scripts/dump-bot-schema.sh`). CI's "Admin panel schema drift" job fails if a bot change makes the dump stale. Besides the sign-in and stats tests, the suite proves the following:

- the production role can do everything the panel needs, and gets `insufficient_privilege` on personal columns, `mtproto_sessions`, writes, DDL and `DROP`;
- starting the panel, and running its migrations twice, leaves the bot's schema identical;
- the panel only ever calls `sendMessage`, and Telegram errors never contain the token.

## Deploy (once)

1. Create the role. Run this as `mensa`, inside the Postgres container:
   ```sh
   psql -U mensa -d mensa -v pw="'<password>'" -f role.sql
   ```
2. Store the same password as a secret:
   ```sh
   printf '%s' '<password>' | docker secret create mensa_admin_db_password -
   ```
3. After the first image publish, make the GHCR package `mensa-telegram-bot-admin` **public**, as the bot's package is. Otherwise Swarm cannot pull it.
4. In Portainer, add a **new stack** (for example `mensa-admin`) from `admin-panel/docker-stack.yml`, with these variables:
   - `ADMIN_VERSION`: for example `0.3.0`
   - `ADMIN_TELEGRAM_IDS`: the same list as the bot
   - `BOT_STACK_NETWORK`: if the bot's stack is not named `mensa`, use `<bot stack>_mensa-internal`

The bot's stack is not touched at any step.
