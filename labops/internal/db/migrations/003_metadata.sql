ALTER TABLE backup_remotes ADD COLUMN IF NOT EXISTS oauth_client_id TEXT NOT NULL DEFAULT '';
UPDATE cassetto_job_runs SET
 size_bytes=coalesce(size_bytes,substring(summary from '([0-9]+) bytes')::bigint),
 items_count=coalesce(items_count,substring(summary from '([0-9]+) items?')::bigint),
 summary=CASE
   WHEN summary LIKE '%bytes evicted' THEN 'Hot-cache eviction completed (estimated size)'
   WHEN summary LIKE '%bytes synced' THEN regexp_replace(summary,' / [0-9]+ bytes synced$', ' synced')
   ELSE trim(regexp_replace(summary, ',? *[0-9]+ bytes( staged)?', '', 'g'))
 END
 WHERE summary ~ '[0-9]+ bytes';
