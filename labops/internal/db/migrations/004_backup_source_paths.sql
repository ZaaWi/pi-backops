WITH desired(id, paths) AS (
  VALUES ('opencode-state', '[".local/share/opencode"]'::jsonb),
         ('grafana-state', '["grafana.db"]'::jsonb)
), sources AS (
  SELECT t.id, t.collector_type, t.config_json AS previous,
         jsonb_set(t.config_json, '{paths}', d.paths) AS config
  FROM backup_targets t JOIN desired d USING (id)
  WHERE t.collector_type = 'sqlite_bundle'
    AND t.config_json->>'claim' = CASE t.id
      WHEN 'opencode-state' THEN 'backup-opencode'
      WHEN 'grafana-state' THEN 'backup-grafana'
    END
), authorized AS (
  INSERT INTO backup_sources(collector_type, config_json)
  SELECT collector_type, config FROM sources ON CONFLICT DO NOTHING
), updated AS (
  UPDATE backup_targets t SET config_json = s.config
  FROM sources s WHERE t.id = s.id AND s.previous <> s.config
  RETURNING s.id, s.collector_type, s.previous
)
DELETE FROM backup_sources b USING updated u
WHERE b.collector_type = u.collector_type AND b.config_json = u.previous
  AND NOT EXISTS (
    SELECT FROM backup_targets t
    WHERE t.id <> u.id AND t.collector_type = u.collector_type AND t.config_json = u.previous
  );
