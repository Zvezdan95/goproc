package gormproc

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// PruneOptions configures how PruneProceduresWithOptions cleans up superseded stored procedures.
type PruneOptions struct {
	// KeepVersions retains up to N most recent superseded versions per base_name (default 0 = keep only active).
	KeepVersions int
	// OlderThan only prunes superseded versions whose created_at in gorm_procedure_registry is older than this duration (default 0 = any age).
	OlderThan time.Duration
	// IncludeRemovedProcedures also prunes procedures in gorm_procedure_registry whose base_name is no longer present in activeProcs (default false).
	IncludeRemovedProcedures bool
	// DryRun computes and returns the full_names that would be pruned without dropping them or deleting registry rows.
	DryRun bool
}

// PruneProcedures drops superseded stored procedures tracked in gorm_procedure_registry
// that are no longer in activeProcs (preserving removed base_names by default).
func PruneProcedures(db *gorm.DB, activeProcs ...ProcedureMeta) error {
	_, err := PruneProceduresWithOptions(db, PruneOptions{}, activeProcs...)
	return err
}

func isMissingRegistryTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "gorm_procedure_registry") {
		return false
	}
	return strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "doesn't exist") ||
		strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "42p01") ||
		strings.Contains(msg, "1146")
}

var flexibleTimestampLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999999 -0700",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

func parseFlexibleTimestampString(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range flexibleTimestampLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseAnyTimestampValue(raw interface{}) (time.Time, bool) {
	switch v := raw.(type) {
	case nil:
		return time.Time{}, false
	case time.Time:
		return v, !v.IsZero()
	case *time.Time:
		if v == nil {
			return time.Time{}, false
		}
		return *v, !v.IsZero()
	case []byte:
		return parseFlexibleTimestampString(string(v))
	case string:
		return parseFlexibleTimestampString(v)
	default:
		return parseFlexibleTimestampString(fmt.Sprint(v))
	}
}

type registryRow struct {
	BaseName     string
	Hash         string
	FullName     string
	Dialect      string
	CreatedAt    time.Time
	HasCreatedAt bool
}

func loadRegistryRows(db *gorm.DB, dialect string) ([]registryRow, error) {
	rows, err := db.Raw(
		"SELECT base_name, hash, full_name, dialect, created_at FROM gorm_procedure_registry WHERE dialect = ? ORDER BY base_name ASC, created_at DESC, full_name DESC",
		dialect,
	).Rows()
	if err != nil {
		if isMissingRegistryTableErr(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to query procedure registry: %w", err)
	}
	defer rows.Close()

	var regRows []registryRow
	for rows.Next() {
		var r registryRow
		var createdRaw interface{}
		if err := rows.Scan(&r.BaseName, &r.Hash, &r.FullName, &r.Dialect, &createdRaw); err != nil {
			return nil, fmt.Errorf("failed to scan procedure registry row: %w", err)
		}
		r.CreatedAt, r.HasCreatedAt = parseAnyTimestampValue(createdRaw)
		regRows = append(regRows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("procedure registry iteration error: %w", err)
	}
	return regRows, nil
}

func selectPruneCandidates(regRows []registryRow, activeProcs []ProcedureMeta, opts PruneOptions) []registryRow {
	activeFullNames := make(map[string]bool, len(activeProcs))
	activeBaseKeys := make(map[string]bool, len(activeProcs))
	for _, p := range activeProcs {
		activeFullNames[p.FullName] = true
		activeBaseKeys[canonicalProcedureBaseKey(p.BaseName, p.FullName, p.Schema)] = true
	}

	keepVersions := max(opts.KeepVersions, 0)
	var cutoff time.Time
	if opts.OlderThan > 0 {
		cutoff = time.Now().Add(-opts.OlderThan)
	}

	inactiveSeen := make(map[string]int)
	var candidates []registryRow
	for _, r := range regRows {
		if activeFullNames[r.FullName] {
			continue
		}
		baseKey := canonicalProcedureBaseKey(r.BaseName, r.FullName, "")
		if !opts.IncludeRemovedProcedures && !activeBaseKeys[baseKey] {
			continue
		}
		inactiveSeen[baseKey]++
		if keepVersions > 0 && inactiveSeen[baseKey] <= keepVersions {
			continue
		}
		if opts.OlderThan > 0 && r.HasCreatedAt && r.CreatedAt.After(cutoff) {
			continue
		}
		candidates = append(candidates, r)
	}
	return candidates
}

// PruneProceduresWithOptions drops superseded stored procedures from the database and gorm_procedure_registry
// according to opts, returning the list of pruned full_names.
func PruneProceduresWithOptions(db *gorm.DB, opts PruneOptions, activeProcs ...ProcedureMeta) ([]string, error) {
	if db == nil {
		return nil, errors.New("gormproc: db cannot be nil")
	}
	if db.Dialector == nil {
		return nil, errors.New("gormproc: db dialector cannot be nil")
	}

	dialect := db.Dialector.Name()
	regRows, err := loadRegistryRows(db, dialect)
	if err != nil || len(regRows) == 0 {
		return nil, err
	}

	strategy, stratErr := newDialectStrategy(dialect)
	candidates := selectPruneCandidates(regRows, activeProcs, opts)

	var pruned []string
	for _, r := range candidates {
		if !isValidQualifiedSQLIdentifier(r.FullName) {
			return pruned, fmt.Errorf("unsafe SQL procedure identifier in registry: %q", r.FullName)
		}
		if !opts.DryRun {
			if stratErr != nil {
				return pruned, stratErr
			}
			if err := strategy.pruneProcedure(db, r.FullName); err != nil {
				return pruned, err
			}
		}
		pruned = append(pruned, r.FullName)
	}
	return pruned, nil
}
