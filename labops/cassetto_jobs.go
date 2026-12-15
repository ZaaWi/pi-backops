package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const cloudVerify = "Cassetto Cloud Verify"

func (v verification) analysis() (string, string) {
	if v.Checked == nil || v.Bytes == nil || v.Missing == nil || v.Corrupt == nil ||
		*v.Checked < 0 || *v.Bytes < 0 || *v.Missing < 0 || *v.Corrupt < 0 {
		return "failed", "Incomplete verification result"
	}
	counts := fmt.Sprintf("%d missing · %d corrupt", *v.Missing, *v.Corrupt)
	if *v.Missing > 0 || *v.Corrupt > 0 {
		return "partial", fmt.Sprintf("%d items checked · %s", *v.Checked, counts)
	}
	if v.Status != "ok" || (v.Matched != nil && *v.Matched != *v.Checked) {
		return "failed", fmt.Sprintf("Verification incomplete · %d items checked · %s", *v.Checked, counts)
	}
	return "succeeded", fmt.Sprintf("%d/%d items verified · %s", *v.Checked, *v.Checked, counts)
}

// Commit the running row before acknowledging the request. The full scan can
// outlast the ingress write deadline and must survive browser disconnects.
func (s *server) startVerification(ctx context.Context) error {
	c, err := s.backups.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	id := "cassetto-" + rand.Text()
	if _, err = c.Exec(ctx, `INSERT INTO cassetto_job_runs(id,operation,trigger) VALUES($1,$2,'manual')`, id, cloudVerify); err != nil {
		return err
	}
	s.verifying.Store(true)
	go s.verifyCloud(context.WithoutCancel(ctx), id)
	return nil
}

func (s *server) verifyCloud(ctx context.Context, id string) {
	defer s.verifying.Store(false)
	var result verification
	code := s.cassetto.call(ctx, "POST", "verify", struct{}{}, &result)
	status, summary := result.analysis()
	if code != 200 {
		result = verification{}
		status, summary = "failed", "Cloud verification failed or service unavailable"
		if code == 409 {
			summary = "Cassetto is busy"
		}
	}
	// Use a fresh connection and deadline even if Dimora timed out.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c, err := s.backups.connect(ctx)
	if err == nil {
		defer c.Close(ctx)
		_, err = c.Exec(ctx, `UPDATE cassetto_job_runs SET ended_at=clock_timestamp(),status=$2,
 items_count=$3,size_bytes=$4,summary=$5 WHERE id=$1`, id, status, result.Checked, result.Bytes, summary)
		if err == nil {
			_, err = c.Exec(ctx, trimCassetto)
		}
	}
	if err != nil {
		log.Print("Cassetto verification finalization failed")
	}
}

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
	if action == "evict_cache" {
		before = s.cassetto.status(ctx)
	}
	_, err = c.Exec(ctx, `INSERT INTO cassetto_job_runs(id,operation,trigger)
 VALUES($1,$2,'manual')`, id, cassettoOperations[action])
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
	var size *int64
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
			size = new(max(0, before.HotBytes-after.HotBytes))
			summary = "Hot-cache eviction completed (estimated size)"
		}
	case action == "sync_now":
		summary = "Sync completed"
	}
	_, err = c.Exec(ctx, `UPDATE cassetto_job_runs SET status=$2,ended_at=clock_timestamp(),summary=$3,error=$4,size_bytes=$5 WHERE id=$1`, id, status, summary, message, size)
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
			changed := !reflect.DeepEqual(st.recentRuns, previous.recentRuns) || st.Result != previous.Result ||
				!sameInstant(st.Started, previous.Started) || !sameInstant(st.Finished, previous.Finished)
			if changed || time.Since(checked) >= time.Minute {
				if err := s.observeCassetto(ctx, st); err != nil {
					log.Print("Cassetto job reconciliation failed")
				} else {
					checked = time.Now()
					previous = st
				}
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

func (s *server) observeCassetto(ctx context.Context, st cassettoStatus) error {
	c, err := s.backups.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('labops.cassetto.jobs'))"); err != nil {
			return err
		}
		// A missing history is not evidence that an observed run disappeared.
		runs := slices.Clone(st.recentRuns)
		var seen []time.Time
		if runs != nil {
			seen = make([]time.Time, 0, len(runs))
		}
		if st.Started != nil && st.Result == "running" &&
			!slices.ContainsFunc(runs, func(r cassettoRun) bool { return r.Started.Equal(*st.Started) }) {
			runs = append(runs, cassettoRun{Started: *st.Started, Status: "running"})
		}
		// Match pending manual requests to the earliest eligible remote start.
		slices.SortFunc(runs, func(a, b cassettoRun) int { return a.Started.Compare(b.Started) })
		for _, run := range runs {
			if run.Started.IsZero() {
				return fmt.Errorf("missing Cassetto run start")
			}
			if seen != nil {
				seen = append(seen, run.Started)
			}
			if err := recordSync(ctx, tx, run); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE cassetto_job_runs SET status='failed',error='Completion could not be confirmed',ended_at=now()
 WHERE status='running' AND ((sync_start IS NULL AND started_at<now()-
 CASE WHEN operation=$2 THEN interval '11 minutes' ELSE interval '5 minutes' END)
 OR (sync_start IS NOT NULL AND sync_start <> ALL($1::timestamptz[])))`, seen, cloudVerify)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, trimCassetto)
		return err
	})
}

func recordSync(ctx context.Context, tx pgx.Tx, run cassettoRun) error {
	end := run.Ended
	if end == nil {
		end = run.Finished
	}
	status, summary := "running", ""
	switch run.Status {
	case "running":
		end = nil
	case "ok":
		status, summary = "succeeded", "Sync completed"
	case "paused":
		status, summary = "partial", "Sync paused"
	case "error":
		status, summary = "failed", "Sync failed"
	default:
		return nil
	}
	if status != "running" {
		if end == nil || end.Before(run.Started) {
			return nil
		}
		if run.Items != nil {
			noun := "items"
			if *run.Items == 1 {
				noun = "item"
			}
			summary = fmt.Sprintf("%d %s synced", *run.Items, noun)
		}
	}
	_, err := tx.Exec(ctx, `UPDATE cassetto_job_runs SET sync_start=$1,started_at=$1 WHERE id=(
 SELECT id FROM cassetto_job_runs WHERE operation=$2 AND status='running' AND sync_start IS NULL
 AND started_at BETWEEN $1::timestamptz-interval '5 minutes' AND $1
 AND NOT EXISTS(SELECT FROM cassetto_job_runs WHERE sync_start=$1)
 ORDER BY started_at DESC LIMIT 1)`, run.Started, cloudSync)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cassetto_job_runs AS j
 (id,operation,trigger,started_at,sync_start,status,ended_at,items_count,size_bytes,summary,error)
 VALUES($1,$2,CASE WHEN EXISTS(SELECT FROM audit_log WHERE scope='cassetto' AND field='sync_now'
 AND ts BETWEEN $3::timestamptz-interval '30 seconds' AND $3) THEN 'manual' ELSE 'scheduled' END,
 $3,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT(sync_start) DO UPDATE SET started_at=$3,status=$4,ended_at=$5,items_count=$6,size_bytes=$7,summary=$8,error=$9
 WHERE (j.status='running' OR j.error='Completion could not be confirmed' OR $4 <> 'running')
 AND (j.started_at,j.status,j.ended_at,j.items_count,j.size_bytes,j.summary,j.error)
 IS DISTINCT FROM ($3,$4,$5,$6,$7,$8,$9)`,
		"cassetto-"+rand.Text(), cloudSync, run.Started, status, end, run.Items, run.Size, summary, run.Error)
	return err
}
