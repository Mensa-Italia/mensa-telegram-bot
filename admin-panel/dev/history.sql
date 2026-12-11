-- FAKE history for the local bench only, so the Trends charts have something to draw.
-- Production history starts empty and fills in once an hour from the real counts.
INSERT INTO admin_panel.daily_stats (day, members, international, active_groups, pending_joins, removals, updated_at)
SELECT (current_date - g)::date,
       640 - g * 2 + (g % 7) - 3 + CASE WHEN g BETWEEN 40 AND 46 THEN 25 ELSE 0 END,
       16 - g / 12,
       CASE WHEN g > 80 THEN 2 ELSE 3 END,
       3 + ((g / 9) % 4) - CASE WHEN g % 9 > 6 THEN 1 ELSE 0 END,
       CASE WHEN g BETWEEN 20 AND 24 THEN 2 WHEN g BETWEEN 60 AND 61 THEN 1 ELSE 0 END,
       now()
FROM generate_series(1, 120) AS g
ON CONFLICT (day) DO NOTHING;
