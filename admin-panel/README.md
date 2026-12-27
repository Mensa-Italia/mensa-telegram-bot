# Admin panel

The web admin panel for the Mensa Italia Telegram bot. It is a **separate service** with its
own Go module, image, container and Swarm stack. It imports nothing from `mensa-bot-refactor/`.
Either one can crash, be redeployed or be removed without touching the other.

| Shared with the bot | How the panel uses it | Why that cannot hurt the bot |
| --- | --- | --- |
| Postgres | Reads the bot's tables, and adds or removes a member. Its own tables live in the `admin_panel` schema. | It connects as its own role, which Postgres limits to the columns it needs: it can insert or delete a member (never as bot admin) and queue their group removals, but cannot update anything or run DDL, and never sees the MTProto session (`db/role.sql`). The pool is capped at 4 connections, every statement has a 5s timeout, and plain `SELECT`s never block writes. |
| Bot token | `sendMessage` only, for sign-in links. | Telegram allows one *update consumer* per token, and that is the bot. Sending does not compete with polling. Sign-in requests are rate-limited (1 per ID per minute, 10 per minute overall). |
| `ADMIN_TELEGRAM_IDS` | Who may sign in. | Read-only, same value as the bot. |
| Traefik host | Routes only `/admin`. | It is a separate router. Every other path still goes to the bot, unchanged. |
| Docker (logs) | The **log relay**, a second container from the same image, streams the bot service's logs to the panel. | The relay is the only container that has the Docker socket. The target service is fixed in its environment, so requests cannot choose it, and the only inputs it takes are `tail`, `since` and `follow`. It sits on a private overlay network with the panel, has no Traefik route and no published port. It reads, and never calls anything else. |

## What it does

- **Sign-in without passwords.** Enter your Telegram ID, and if it is in `ADMIN_TELEGRAM_IDS` the bot account DMs you a one-time link (10 minutes, single use). The link opens a page with a button. The token is only consumed by the button's POST, so link previews cannot burn it. You then get a 12h session (HttpOnly, Secure, SameSite=Strict cookie). The admin list is checked again on every request. Only SHA-256 hashes of tokens are stored.
- **Dashboard** of aggregated figures, refreshed every 15s: members (Italian / international, by language), groups and their member counts, buffered join requests, removals still owed after `/elimina`, and members never synced or in no group.
- **Trends.** The bot keeps no history, so the panel snapshots the counts every hour into `admin_panel.daily_stats`. You get line charts over 30, 90 or 365 days, with a table view. History starts the day the panel is deployed.
- **Members.** Find a member by name, e-mail, member number or Telegram ID, then:
  - **remove** them (after a confirmation page): the profile is deleted and their groups are queued in `pending_removals`, which the bot drains by kicking them, within an hour by default. It is not a ban;
  - **add** one by hand, Italian or international, with no check against the Mensa app. Join requests they already made are approved when they send `/approva` to the bot.
  - The panel's logs record who did what, by Telegram ID only.
- **Broadcasts** to every active member, in their language:
  - texts in IT (required, and the fallback for everyone else), EN, ES and DE, as plain text or Telegram HTML;
  - a test send to yourself, then a review page where you must type the number of recipients;
  - live progress, and a cancel button.
  - The recipient list is frozen at start. Nobody gets the message twice: if the panel dies mid-send, the affected row is marked `unknown` and is never resent. One broadcast runs at a time. The rate is 10 msg/s (`BROADCAST_PER_SECOND`, max 25), which leaves most of Telegram's per-token limit to the bot.
- **Bot logs**, live: the last 500 lines and then a stream, with level and text filters.

## Try it locally

You need Docker. No compose is required, and you need neither a bot nor the real database.

```sh
./dev/up.sh        # then open http://localhost:8081/admin
./dev/down.sh      # remove everything
```

This starts Postgres with the bot's **real** schema, about 640 fake members, 120 days of fake history and the production role. The panel connects as that role. The bench also runs a fake bot that logs the way the real one does, and the log relay reading it. Without `BOT_TOKEN`, broadcasts and test sends are only logged, so you can run a real broadcast to the fake members safely.

- Without `BOT_TOKEN`, the sign-in link is printed in the panel's logs (`docker logs mensa-admin-dev-panel`). On the login page enter `111`.
- To receive the link on Telegram, use your own ID and a bot whose Start you have pressed: `BOT_TOKEN=... ADMIN_TELEGRAM_IDS=<your id> ./dev/up.sh`.

## Tests

```sh
go test -race ./...    # needs Docker (testcontainers); DB tests skip without it
```

They load `testdata/bot_schema.sql`, which is the bot's real schema dumped from its own AutoMigrate (`scripts/dump-bot-schema.sh`). CI's "Admin panel schema drift" job fails if a bot change makes the dump stale. Besides the sign-in and stats tests, the suite proves the following:

- the production role can do everything the panel needs, and gets `insufficient_privilege` on `mtproto_sessions`, updates, bot-admin inserts, DDL and `DROP`;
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

### Upgrading a panel deployed before the Members page

Run `role.sql` once more, as in step 1 (any value for `pw` will do). The `CREATE ROLE` line fails because the role exists, which is expected and leaves its password alone; the new grants are applied. Without them the Members page says so.
