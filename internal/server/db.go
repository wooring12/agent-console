package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	appassets "agent-console/app"
)

const MaxHours = 24.0 * 3660.0

// APIError represents a structured HTTP error returned as {"error": detail}.
type APIError struct {
	Status int
	Detail any
}

func (e *APIError) Error() string {
	return fmt.Sprintf("http %d: %v", e.Status, e.Detail)
}

func newAPIError(status int, detail any) *APIError {
	return &APIError{Status: status, Detail: detail}
}

// Tx abstracts a database transaction for handlers that perform multi-step writes.
type Tx interface {
	QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error)
	QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error)
	Exec(ctx context.Context, sql string, args ...any) error
}

// Store abstracts database access so HTTP handlers can be unit-tested without live Postgres.
type Store interface {
	QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error)
	QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error)
	Exec(ctx context.Context, sql string, args ...any) error
	WithTx(ctx context.Context, fn func(tx Tx) error) error
	Pool() *pgxpool.Pool
}

// PGStore implements Store backed by a pgxpool.Pool.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGPool creates a pgxpool configured with UTC session timezone.
func NewPGPool(ctx context.Context, dbURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, err
	}
	cfg.MinConns = 1
	cfg.MaxConns = 8
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET TIME ZONE 'UTC'")
		return err
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// NewPGStore wraps a pgxpool.Pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (p *PGStore) Pool() *pgxpool.Pool {
	return p.pool
}

func (p *PGStore) QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDynamicRows(rows)
}

func (p *PGStore) QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error) {
	rows, err := p.QueryRows(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func (p *PGStore) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := p.pool.Exec(ctx, sql, args...)
	return err
}

func (p *PGStore) WithTx(ctx context.Context, fn func(tx Tx) error) error {
	pgTx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	w := &pgTxWrap{tx: pgTx}
	if err := fn(w); err != nil {
		_ = pgTx.Rollback(ctx)
		return err
	}
	return pgTx.Commit(ctx)
}

type pgTxWrap struct {
	tx pgx.Tx
}

func (w *pgTxWrap) QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	rows, err := w.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDynamicRows(rows)
}

func (w *pgTxWrap) QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error) {
	rows, err := w.QueryRows(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func (w *pgTxWrap) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := w.tx.Exec(ctx, sql, args...)
	return err
}

func scanDynamicRows(rows pgx.Rows) ([]map[string]any, error) {
	fds := rows.FieldDescriptions()
	out := make([]map[string]any, 0)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		m := make(map[string]any, len(fds))
		for i, fd := range fds {
			m[string(fd.Name)] = normalizePGVal(vals[i])
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizePGVal(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case time.Time:
		return x.UTC()
	case pgtype.Numeric:
		return normalizeNumeric(x)
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", x[0:4], x[4:6], x[6:8], x[8:10], x[10:16])
	case pgtype.UUID:
		if !x.Valid {
			return nil
		}
		b := x.Bytes
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	case []string:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []*string:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, s := range x {
			if s == nil {
				out[i] = nil
			} else {
				out[i] = *s
			}
		}
		return out
	case []int32:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = n
		}
		return out
	case []int64:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = n
		}
		return out
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = normalizePGVal(el)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizePGVal(val)
		}
		return out
	case []byte:
		return string(x)
	default:
		return v
	}
}

// Migrate applies ordered SQL migrations in console.schema_version and ensures console.orcarouter_catalog exists.
func Migrate(ctx context.Context, pool *pgxpool.Pool, sqlDir string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS console.schema_version (version int PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}

	done := make(map[int]bool)
	rows, err := tx.Query(ctx, "SELECT version FROM console.schema_version")
	if err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			_ = tx.Rollback(ctx)
			return err
		}
		done[v] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		_ = tx.Rollback(ctx)
		return err
	}
	rows.Close()

	files, err := loadSQLMigrations(sqlDir)
	if err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	for _, mf := range files {
		if done[mf.version] {
			continue
		}
		log.Printf("apply migration %s", mf.name)
		if _, err := tx.Exec(ctx, mf.content, pgx.QueryExecModeSimpleProtocol); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s failed: %w", mf.name, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO console.schema_version (version) VALUES ($1) ON CONFLICT DO NOTHING", mf.version); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
	}

	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS console.orcarouter_catalog (
		full_id                text             PRIMARY KEY,
		provider               text             NOT NULL,
		model_slug             text             NOT NULL,
		display_name           text,
		context_length         int,
		max_completion_tokens  int,
		prompt_cost            double precision,
		completion_cost        double precision,
		prompt_per_million     double precision,
		completion_per_million double precision,
		is_free                boolean          NOT NULL DEFAULT false,
		raw                    jsonb            NOT NULL DEFAULT '{}'::jsonb,
		fetched_at             timestamptz      NOT NULL DEFAULT now()
	)`); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if _, err := tx.Exec(ctx, "CREATE INDEX IF NOT EXISTS orcarouter_catalog_provider_idx ON console.orcarouter_catalog (provider, model_slug)"); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

type sqlMigration struct {
	version int
	name    string
	content string
}

func loadSQLMigrations(sqlDir string) ([]sqlMigration, error) {
	var out []sqlMigration
	if sqlDir != "" {
		if matches, err := filepath.Glob(filepath.Join(sqlDir, "*.sql")); err == nil && len(matches) > 0 {
			sort.Strings(matches)
			for _, p := range matches {
				base := filepath.Base(p)
				ver, err := strconv.Atoi(strings.SplitN(base, "_", 2)[0])
				if err != nil {
					continue
				}
				b, err := os.ReadFile(p)
				if err != nil {
					return nil, err
				}
				out = append(out, sqlMigration{version: ver, name: base, content: string(b)})
			}
			sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
			return out, nil
		}
	}
	entries, err := fs.Glob(appassets.SQLFS, "sql/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(entries)
	for _, p := range entries {
		base := filepath.Base(p)
		ver, err := strconv.Atoi(strings.SplitN(base, "_", 2)[0])
		if err != nil {
			continue
		}
		b, err := appassets.SQLFS.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, sqlMigration{version: ver, name: base, content: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// CheckDisplayTZ validates DISPLAY_TZ against PostgreSQL and falls back to UTC on failure.
func CheckDisplayTZ(ctx context.Context, store Store, tz string) string {
	if tz == "" {
		return "UTC"
	}
	_, err := store.QueryRow(ctx, "SELECT now() AT TIME ZONE $1 AS t", tz)
	if err != nil {
		log.Printf("DISPLAY_TZ %q 인식 불가 → UTC 사용: %v", tz, err)
		return "UTC"
	}
	return tz
}

// MapDBError translates PostgreSQL errors into FastAPI-compatible HTTP APIError responses.
func MapDBError(r *http.Request, err error) *APIError {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code == "57014" {
			log.Printf("조회 시간 초과: %s %s", r.Method, r.URL.Path)
			return newAPIError(http.StatusGatewayTimeout, "조회 시간 초과(30초). 기간·검색 조건 축소 필요")
		}
		if strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23") {
			log.Printf("입력값 제약 위반: %s %s: %v", r.Method, r.URL.Path, err)
			return newAPIError(http.StatusBadRequest, "입력값 오류(형식·허용값 위반)")
		}
	}
	log.Printf("DB 오류: %s %s: %v", r.Method, r.URL.Path, err)
	return newAPIError(http.StatusInternalServerError, "DB 오류")
}

// Like escapes %, _, and \ for ILIKE substring search.
func Like(text string) *string {
	if text == "" {
		return nil
	}
	s := strings.ReplaceAll(text, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	res := "%" + s + "%"
	return &res
}

// ParseTime parses ISO-8601 timestamps into UTC (treating naive values as UTC).
func ParseTime(v, name string) (time.Time, *APIError) {
	s := strings.TrimSpace(v)
	if strings.HasSuffix(s, "Z") {
		s = strings.TrimSuffix(s, "Z") + "+00:00"
	}
	s = strings.ReplaceAll(s, " ", "T")
	tzLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999-07:00",
		"2006-01-02T15:04:05-07:00",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	naiveLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range naiveLayouts {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, newAPIError(http.StatusBadRequest, name+" 형식 오류(ISO 8601 필요)")
}

// TimeWindow computes [t0, t1] from hours or explicit ISO-8601 start/end parameters.
func TimeWindow(hours *float64, start, end string) (time.Time, time.Time, *APIError) {
	now := time.Now().UTC()
	if hours != nil {
		h := *hours
		if math.IsNaN(h) || math.IsInf(h, 0) || h < 0 || h > MaxHours {
			return time.Time{}, time.Time{}, newAPIError(http.StatusBadRequest, "hours 범위 오류")
		}
	}
	t1 := now
	if end != "" {
		var apiErr *APIError
		t1, apiErr = ParseTime(end, "end")
		if apiErr != nil {
			return time.Time{}, time.Time{}, apiErr
		}
	}
	var t0 time.Time
	if start != "" {
		var apiErr *APIError
		t0, apiErr = ParseTime(start, "start")
		if apiErr != nil {
			return time.Time{}, time.Time{}, apiErr
		}
	} else {
		h := 24.0
		if hours != nil && *hours != 0 {
			h = *hours
		}
		t0 = t1.Add(-time.Duration(h * float64(time.Hour)))
	}
	return t0, t1, nil
}

// BucketOf chooses "hour" for <= 48h windows and "day" otherwise.
func BucketOf(hours float64) string {
	if hours <= 48 {
		return "hour"
	}
	return "day"
}

// BucketSQL constructs the Postgres date_trunc expression.
func BucketSQL(col, bucket string, naiveUTC bool) string {
	c := col
	if naiveUTC {
		c = "(" + col + " AT TIME ZONE 'UTC')"
	}
	if bucket == "day" {
		return fmt.Sprintf("date_trunc('day', %s, @tz)", c)
	}
	return fmt.Sprintf("date_trunc('hour', %s)", c)
}

func (s *Server) bucketList(ctx context.Context, t0, t1 time.Time, bucket string) ([]any, error) {
	step := "1 hour"
	if bucket == "day" {
		step = "1 day"
	}
	sql := fmt.Sprintf(
		`SELECT g FROM generate_series(date_trunc('%s', @t0::timestamptz, @tz), @t1::timestamptz, interval '%s', @tz) g ORDER BY g DESC LIMIT 400`,
		bucket, step,
	)
	rows, err := s.store.QueryRows(ctx, sql, pgx.NamedArgs{"t0": t0, "t1": t1, "tz": s.displayTZ})
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i]["g"])
	}
	return out, nil
}
