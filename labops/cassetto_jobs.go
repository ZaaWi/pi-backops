package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const cloudSync = "Cassetto Cloud Sync"

var cassettoOperations = map[string]string{
	"sync_now": cloudSync, "evict_cache": "Cassetto Hot-Cache Evict", "test_remote": "Cassetto Remote Test",
}

const trimCassetto = `DELETE FROM cassetto_job_runs WHERE id IN
 (SELECT id FROM cassetto_job_runs WHERE ended_at IS NOT NULL ORDER BY started_at DESC,id DESC OFFSET 200)`

// The action endpoint accepts sync asynchronously. Keep the intent visible
// until Dimora reports its actual start and finish, including across restarts.
func (s *server) runCassettoAction(ctx context.Context, action string, body any) int {
	c, err := s.backups.connect(ctx)
	if err != nil {
		return 503
	}
	defer c.Close(context.Background())
	id := "cassetto-" + rand.Text()
	var before cassettoStatus
	var items, bytes *int64
	if action != "test_remote" {
		before = s.cassetto.status(ctx)
		if before.Reachable {
			items, bytes = &before.Queued, &before.StagedBytes
			if action == "evict_cache" {
				bytes = &before.HotBytes
			}
		}
	}
	_, err = c.Exec(ctx, `INSERT INTO cassetto_job_runs(id,operation,trigger,initial_items,initial_bytes)
 VALUES($1,$2,'manual',$3,$4)`, id, cassettoOperations[action], items, bytes)
	if err != nil {
		return 503
	}
	// A browser disconnect must not abandon an accepted operation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	code := s.cassetto.call(ctx, "POST", "actions", body, nil)
	if action == "sync_now" && code == 202 {
		return code
	}
	status, summary, message := "succeeded", "Remote connection verified", ""
	switch {
	case code != 200 && code != 202:
		status, summary, message = "failed", "", "Cassetto operation failed or service unavailable"
		if code == 409 {
			message = "Cassetto is busy"
		}
	case action == "evict_cache":
		summary = "Hot-cache eviction completed"
		if after := s.cassetto.status(ctx); before.Reachable && after.Reachable {
			summary = fmt.Sprintf("Estimated %d bytes evicted", max(0, before.HotBytes-after.HotBytes))
		}
	case action == "sync_now":
		summary = "Sync completed"
	}
	_, err = c.Exec(ctx, `UPDATE cassetto_job_runs SET status=$2,ended_at=clock_timestamp(),summary=$3,error=$4 WHERE id=$1`, id, status, summary, message)
	if err == nil {
		_, err = c.Exec(ctx, trimCassetto)
	}
	if err != nil {
		log.Print("Cassetto job finalization failed")
		return 503
	}
	return code
}

func (s *server) trackCassetto(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var previous cassettoStatus
	var checked time.Time
	for {
		// Poll outside the mutation lock so a slow remote read cannot block an
		// operator. Revisit unchanged state periodically to expire stale requests.
		st := s.cassetto.status(ctx)
		if st.Reachable {
			changed := st.Result != previous.Result || !sameInstant(st.Started, previous.Started) || !sameInstant(st.Finished, previous.Finished)
			if changed || time.Since(checked) >= time.Minute {
				if err := s.observeCassetto(ctx, st, previous); err != nil {
					log.Print("Cassetto job reconciliation failed")
				} else {
					checked = time.Now()
					previous = st
				}
			} else {
				previous = st
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func sameInstant(a, b *time.Time) bool {
	return a == b || (a != nil && b != nil && a.Equal(*b))
}

func (s *server) observeCassetto(ctx context.Context, st, previous cassettoStatus) error {
	c, err := s.backups.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('labops.cassetto.jobs'))"); err != nil {
			return err
		}
		finished := slices.Contains([]string{"ok", "paused", "error"}, st.Result) && st.Finished != nil && st.Started != nil && !st.Finished.Before(*st.Started)
		if st.Started != nil && (st.Result == "running" || finished) {
			if err := recordSync(ctx, tx, st, previous); err != nil {
				return err
			}
		}
		// Recover interrupted requests and observations superseded while offline.
		tag, err := tx.Exec(ctx, `UPDATE cassetto_job_runs SET status='failed',error='Completion could not be confirmed',ended_at=now()
 WHERE status='running' AND ((sync_start IS NULL AND started_at<now()-interval '5 minutes') OR sync_start<$1)`, st.Started)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 || st.Started != nil {
			_, err = tx.Exec(ctx, trimCassetto)
		}
		return err
	})
}

func recordSync(ctx context.Context, tx pgx.Tx, st, previous cassettoStatus) error {
	var items, bytes *int64
	var done bool
	err := tx.QueryRow(ctx, `SELECT initial_items,initial_bytes,ended_at IS NOT NULL FROM cassetto_job_runs WHERE sync_start=$1`, st.Started).Scan(&items, &bytes, &done)
	if err == pgx.ErrNoRows {
		// Only bind a fresh manual request to a new remote start, never the
		// previous completed sync still exposed by the status endpoint.
		err = tx.QueryRow(ctx, `UPDATE cassetto_job_runs SET sync_start=$1,started_at=$1 WHERE id=(
 SELECT id FROM cassetto_job_runs WHERE operation=$2 AND status='running' AND sync_start IS NULL
 AND started_at BETWEEN $1::timestamptz-interval '5 minutes' AND $1
 ORDER BY started_at DESC LIMIT 1) RETURNING initial_items,initial_bytes`, st.Started, cloudSync).Scan(&items, &bytes)
		if err == pgx.ErrNoRows {
			if previous.Reachable {
				items, bytes = &previous.Queued, &previous.StagedBytes
			}
			_, err = tx.Exec(ctx, `INSERT INTO cassetto_job_runs(id,operation,trigger,started_at,sync_start,initial_items,initial_bytes)
 VALUES($1,$2,CASE WHEN EXISTS(SELECT FROM audit_log WHERE scope='cassetto' AND field='sync_now'
 AND ts BETWEEN $3::timestamptz-interval '30 seconds' AND $3) THEN 'manual' ELSE 'scheduled' END,$3,$3,$4,$5)`,
				"cassetto-"+rand.Text(), cloudSync, st.Started, items, bytes)
		}
	}
	if err != nil || done || st.Result == "running" {
		return err
	}
	status, message := "succeeded", ""
	switch st.Result {
	case "ok":
	case "paused":
		status, message = "partial", "Sync paused"
	case "error":
		status, message = "failed", "Cloud transfer or verification failed"
	default:
		return nil
	}
	summary := fmt.Sprintf("%d items queued, %d bytes staged", st.Queued, st.StagedBytes)
	if items != nil && bytes != nil {
		summary = fmt.Sprintf("Estimated %d items / %d bytes synced", max(0, *items-st.Queued), max(0, *bytes-st.StagedBytes))
	}
	_, err = tx.Exec(ctx, `UPDATE cassetto_job_runs SET status=$2,ended_at=$3,summary=$4,error=$5 WHERE sync_start=$1`, st.Started, status, st.Finished, summary, message)
	return err
}
