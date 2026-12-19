package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

type ompProvider struct{}

func (ompProvider) Name() string { return "omp" }

func (ompProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
	return piOMPList(ctx, "omp", true, store, opts)
}

func (ompProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	return piOMPReadTurns(ctx, true, store, id, opts)
}

// loadOMPHistoryTitles reads fallback explicit titles from <root>/history.db
// (session_titles), matching strictly against discovered .jsonl session IDs so
// orphan DB rows are ignored.
func loadOMPHistoryTitles(ctx context.Context, rootDir string, ids map[string]struct{}) (map[string]string, string) {
	if len(ids) == 0 {
		return nil, ""
	}
	idList := make([]string, 0, len(ids))
	for id := range ids {
		if IsValidSessionID(id) {
			idList = append(idList, id)
		}
	}
	if len(idList) == 0 {
		return nil, ""
	}
	slices.Sort(idList)

	out := make(map[string]string)
	err := withReadOnlySQLite(ctx, rootDir, "history.db", func(qctx context.Context, db *sql.DB) error {
		idCol, titleCol, cerr := detectOMPSessionTitlesColumns(qctx, db)
		if cerr != nil {
			return cerr
		}
		if idCol == "" || titleCol == "" {
			return fmt.Errorf("session_titles table missing expected columns")
		}
		const batchSize = 400
		for start := 0; start < len(idList); start += batchSize {
			end := min(start+batchSize, len(idList))
			batch := idList[start:end]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			// #nosec G201 -- idCol/titleCol are allow-listed PRAGMA column names and placeholders are static "?" markers
			query := fmt.Sprintf(`SELECT %s, %s FROM session_titles WHERE %s IN (%s)`, idCol, titleCol, idCol, placeholders)
			rows, qerr := db.QueryContext(qctx, query, args...)
			if qerr != nil {
				return qerr
			}
			for rows.Next() {
				var sid, title sql.NullString
				if serr := rows.Scan(&sid, &title); serr != nil {
					_ = rows.Close()
					return serr
				}
				if sid.Valid && title.Valid {
					if t := strings.TrimSpace(title.String); t != "" {
						out[sid.String] = t
					}
				}
			}
			rerr := rows.Err()
			_ = rows.Close()
			if rerr != nil {
				return rerr
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, "history.db: " + err.Error()
	}
	return out, ""
}

func detectOMPSessionTitlesColumns(ctx context.Context, db *sql.DB) (idCol, titleCol string, err error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(session_titles)`)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notNull    int
			dflt       sql.NullString
			pk         int
		)
		if serr := rows.Scan(&cid, &name, &ctyp, &notNull, &dflt, &pk); serr != nil {
			return "", "", serr
		}
		switch name {
		case "session_id":
			idCol = "session_id"
		case "id":
			if idCol == "" {
				idCol = "id"
			}
		case "title":
			titleCol = "title"
		case "name":
			if titleCol == "" {
				titleCol = "name"
			}
		}
	}
	return idCol, titleCol, rows.Err()
}
