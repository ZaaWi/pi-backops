package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Entry is one changed field within a change. `before`/`after` are raw
// payload fragments; secrets are represented by their checksums upstream.
type Entry struct {
	Field  string          `json:"field"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

// Row is a materialized audit_log row for the UI's recent-changes panel.
type Row struct {
	ID     int64           `json:"id"`
	TS     time.Time       `json:"ts"`
	Actor  string          `json:"actor"`
	Scope  string          `json:"scope"`
	Field  string          `json:"field"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
	Reason string          `json:"reason"`
}

func jsonOrNull(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return string(raw)
}

// defaultNull guarantees a valid JSON literal for empty SQL text columns so
// json.RawMessage never holds zero-length bytes (which the encoding layer
// rejects as unexpected end of JSON input).
func defaultNull(value string) string {
	if value == "" {
		return "null"
	}
	return value
}

type Filter struct {
	Scope      string
	Page, Size int
}

func Parse(q url.Values) (Filter, error) {
	f := Filter{Scope: q.Get("scope"), Page: 1, Size: 50}
	for k, v := range map[string]*int{"page": &f.Page, "page_size": &f.Size} {
		if q.Has(k) {
			n, e := strconv.Atoi(q.Get(k))
			if e != nil || n < 1 || n > 1000000 {
				return f, errors.New("invalid pagination")
			}
			*v = n
		}
	}
	if f.Size > 100 || len(f.Scope) > 100 {
		return f, errors.New("invalid audit filter")
	}
	return f, nil
}
func Append(ctx context.Context, tx pgx.Tx, actor, scope, reason string, entries []Entry) error {
	for _, e := range entries {
		if _, err := tx.Exec(ctx,
			`INSERT INTO audit_log (actor, scope, field, before_val, after_val, reason)
			 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6)`,
			actor, scope, e.Field, jsonOrNull(e.Before), jsonOrNull(e.After), reason); err != nil {
			return fmt.Errorf("pg insert audit_log: %w", err)
		}
	}
	return nil
}
func List(ctx context.Context, conn *pgxpool.Conn, f Filter) ([]Row, error) {
	rows, err := conn.Query(ctx,
		`SELECT id, ts, actor, scope, field,
		        COALESCE(before_val::text, 'null'), COALESCE(after_val::text, 'null'), reason
		 FROM audit_log WHERE ($1='' OR scope=$1) ORDER BY id DESC LIMIT $2 OFFSET $3`, f.Scope, f.Size, (f.Page-1)*f.Size)
	if err != nil {
		return nil, fmt.Errorf("pg audit select: %w", err)
	}
	defer rows.Close()

	out := []Row{}
	for rows.Next() {
		var r Row
		var before, after string
		if err := rows.Scan(&r.ID, &r.TS, &r.Actor, &r.Scope, &r.Field, &before, &after, &r.Reason); err != nil {
			return nil, fmt.Errorf("pg audit scan: %w", err)
		}
		r.Before = json.RawMessage(defaultNull(before))
		r.After = json.RawMessage(defaultNull(after))
		out = append(out, r)
	}
	return out, rows.Err()
}
func ValidReason(s string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(s)) >= 4 && len(s) <= 512 && !strings.ContainsAny(s, "\n\r\x00")
}
