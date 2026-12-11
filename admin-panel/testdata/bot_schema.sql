-- The bot's schema, as its own GORM AutoMigrate creates it. GENERATED: do not edit.
-- Regenerate with ./scripts/dump-bot-schema.sh (CI fails if it is stale).

CREATE TABLE public.groups (
    group_id bigint NOT NULL,
    status text DEFAULT ''::text NOT NULL,
    title text,
    updated_at timestamp with time zone
);

CREATE TABLE public.groups_associations (
    user_id bigint NOT NULL,
    group_id bigint NOT NULL,
    is_group_admin boolean DEFAULT false
);

CREATE TABLE public.mtproto_sessions (
    bot_id bigint NOT NULL,
    data bytea NOT NULL,
    updated_at timestamp with time zone
);

CREATE TABLE public.pending_join_requests (
    user_id bigint NOT NULL,
    group_id bigint NOT NULL,
    created_at timestamp with time zone,
    reminded_at timestamp with time zone
);

CREATE TABLE public.pending_removals (
    user_id bigint NOT NULL,
    group_id bigint NOT NULL,
    attempts bigint DEFAULT 0 NOT NULL,
    last_error text,
    created_at timestamp with time zone,
    updated_at timestamp with time zone
);

CREATE TABLE public.user_preferences (
    telegram_id bigint NOT NULL,
    language text NOT NULL
);

CREATE TABLE public.users (
    telegram_id bigint NOT NULL,
    mensa_email text NOT NULL,
    first_name text NOT NULL,
    last_name text NOT NULL,
    member_number bigint NOT NULL,
    is_bot_admin boolean DEFAULT false,
    is_international boolean DEFAULT false,
    language text DEFAULT 'it'::text,
    groups_synced_at timestamp with time zone
);

ALTER TABLE ONLY public.groups_associations
    ADD CONSTRAINT groups_associations_pkey PRIMARY KEY (user_id, group_id);

ALTER TABLE ONLY public.groups
    ADD CONSTRAINT groups_pkey PRIMARY KEY (group_id);

ALTER TABLE ONLY public.mtproto_sessions
    ADD CONSTRAINT mtproto_sessions_pkey PRIMARY KEY (bot_id);

ALTER TABLE ONLY public.pending_join_requests
    ADD CONSTRAINT pending_join_requests_pkey PRIMARY KEY (user_id, group_id);

ALTER TABLE ONLY public.pending_removals
    ADD CONSTRAINT pending_removals_pkey PRIMARY KEY (user_id, group_id);

ALTER TABLE ONLY public.user_preferences
    ADD CONSTRAINT user_preferences_pkey PRIMARY KEY (telegram_id);

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (telegram_id);

ALTER TABLE ONLY public.groups_associations
    ADD CONSTRAINT fk_groups_associations_user FOREIGN KEY (user_id) REFERENCES public.users(telegram_id) ON UPDATE CASCADE ON DELETE CASCADE;

ALTER TABLE ONLY public.groups_associations
    ADD CONSTRAINT fk_groups_group_associations FOREIGN KEY (group_id) REFERENCES public.groups(group_id) ON UPDATE CASCADE ON DELETE CASCADE;

