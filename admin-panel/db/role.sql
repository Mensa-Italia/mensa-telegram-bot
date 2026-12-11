-- The admin panel's own Postgres role. Run ONCE, as the bot's database owner (mensa):
--
--   psql -U mensa -d mensa -v pw="'<password>'" -f role.sql
--
-- What it can do, enforced by Postgres and not by the panel's code:
--   * read ONLY the columns its aggregates need. E-mails, names and member numbers are not
--     granted at all, and neither is mtproto_sessions (the bot's MTProto login);
--   * write nothing in the bot's tables;
--   * own the admin_panel schema, where its own tables live.
-- Re-runnable: every statement tolerates having run before, except CREATE ROLE.

CREATE ROLE mensa_admin LOGIN PASSWORD :pw CONNECTION LIMIT 6;

GRANT CONNECT ON DATABASE mensa TO mensa_admin;
GRANT USAGE ON SCHEMA public TO mensa_admin;

GRANT SELECT (telegram_id, is_international, language, groups_synced_at) ON public.users TO mensa_admin;
GRANT SELECT (group_id, status, title) ON public.groups TO mensa_admin;
GRANT SELECT (user_id, group_id) ON public.groups_associations TO mensa_admin;
GRANT SELECT (user_id, created_at, reminded_at) ON public.pending_join_requests TO mensa_admin;
GRANT SELECT (attempts) ON public.pending_removals TO mensa_admin;

CREATE SCHEMA IF NOT EXISTS admin_panel AUTHORIZATION mensa_admin;
-- In case the panel was first started as mensa and created the schema itself. If it also
-- created tables, run DROP SCHEMA admin_panel CASCADE before this script instead: the
-- panel recreates them, and all that is lost is open sessions.
ALTER SCHEMA admin_panel OWNER TO mensa_admin;
