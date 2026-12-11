-- Fake data for local testing. Loaded after testdata/bot_schema.sql.
INSERT INTO public.groups (group_id, status, title, updated_at) VALUES
  (-1001, 'admin', 'Mensa Italia', now()),
  (-1002, 'admin', 'Mensa Lombardia', now()),
  (-1003, 'member', 'SIG Giochi da tavolo', now()),
  (-1004, 'left', 'Vecchio gruppo', now());

INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, is_international, language, groups_synced_at)
SELECT 100000 + i, 'socio' || i || '@mensa.it', 'Nome' || i, 'Cognome' || i, 5000 + i,
       i % 40 = 0,
       CASE WHEN i % 17 = 0 THEN 'en' WHEN i % 29 = 0 THEN 'de' WHEN i % 53 = 0 THEN 'es' ELSE 'it' END,
       CASE WHEN i % 90 = 0 THEN NULL ELSE now() END
FROM generate_series(1, 640) AS i;

INSERT INTO public.groups_associations (user_id, group_id)
SELECT 100000 + i, -1001 FROM generate_series(1, 520) AS i
UNION ALL SELECT 100000 + i, -1002 FROM generate_series(1, 640, 3) AS i
UNION ALL SELECT 100000 + i, -1003 FROM generate_series(1, 640, 11) AS i
UNION ALL SELECT 100000 + i, -1004 FROM generate_series(1, 30) AS i;

INSERT INTO public.pending_join_requests (user_id, group_id, created_at, reminded_at) VALUES
  (900001, -1001, now() - interval '3 days', now() - interval '2 days'),
  (900002, -1001, now() - interval '5 hours', NULL),
  (900003, -1002, now() - interval '20 minutes', NULL);

INSERT INTO public.pending_removals (user_id, group_id, attempts, last_error, created_at, updated_at) VALUES
  (900010, -1002, 3, 'Bad Request: not enough rights', now(), now());
