package scope

import (
	"slices"
	"strings"

	"gorm.io/gorm"
)

const MaxDeleteBatch = 100

type DeleteTarget struct {
	ID       string
	Revision int64
}

// DeleteBatch requires an application transaction. The caller must return
// any error to roll back the entire batch and recheck authority before commit.
// Only the locked, persisted row is used for policy and application checks.
func (p *Plan) DeleteBatch(tx *gorm.DB, table string, targets []DeleteTarget, guard func(Facts) error) error {
	if len(targets) == 0 || len(targets) > MaxDeleteBatch {
		return ErrInvalid
	}
	if guard == nil {
		return ErrUnsupported
	}
	// Pair revisions before sorting. Lock in a stable order across requests.
	ordered := slices.Clone(targets)
	slices.SortFunc(ordered, func(a, b DeleteTarget) int { return strings.Compare(a.ID, b.ID) })
	for i, t := range ordered {
		if t.ID == "" || len(t.ID) > 191 || strings.ContainsRune(t.ID, 0) || t.Revision < 1 || i > 0 && t.ID == ordered[i-1].ID {
			return ErrInvalid
		}
	}
	tx, err := p.writeTx(tx, table)
	if err != nil {
		return err
	}
	dialect := sqlQuery{pg: tx.Dialector.Name() == "postgres"}
	predicate := `id COLLATE "C"=? AND revision=?`
	if !dialect.pg {
		if err := checkSQLiteDelete(tx, table); err != nil {
			return err
		}
		predicate = "+id COLLATE BINARY=? AND revision=?"
	}
	stmt := "DELETE FROM " + dialect.source(table) + " WHERE " + predicate
	for _, t := range ordered {
		row, err := p.fetch(tx, table, t.ID)
		if err != nil {
			return err
		}
		if err := p.deletable(row); err != nil {
			return err
		}
		if err := guard(row); err != nil {
			return err
		}
		if row["revision"].native() != t.Revision {
			return ErrConflict
		}
		result := tx.Exec(stmt, t.ID, t.Revision)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrConflict
		}
	}
	return nil
}

func (p *Plan) deletable(row Facts) error {
	facts, err := p.bind(row)
	if err != nil {
		return err
	}
	allowed := false
	for _, rule := range p.rules {
		if rule.Delete && rule.When.match(facts) {
			if rule.Deny {
				return ErrDenied
			}
			allowed = true
		}
	}
	if !allowed {
		return ErrDenied
	}
	// This also applies row-wide denials, hidden fields and masks.
	return p.visibleVersion(row)
}

// Reject implicit effects on rows outside the plan, including inbound
// references (ON DELETE CASCADE, SET NULL or SET DEFAULT) and temp triggers.
func checkSQLiteDelete(tx *gorm.DB, table string) error {
	var safe bool
	err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM pragma_table_list WHERE schema='main' AND name=? AND type='table')
        AND (SELECT count(*) FROM pragma_table_xinfo(?, 'main') WHERE pk<>0)=1
        AND EXISTS(SELECT 1 FROM pragma_table_xinfo(?, 'main') WHERE name='id' AND pk=1)
        AND NOT EXISTS(SELECT 1 FROM pragma_table_xinfo(?, 'main') WHERE hidden<>0)
        AND NOT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE type='trigger' AND tbl_name=? COLLATE NOCASE)
        AND NOT EXISTS(SELECT 1 FROM temp.sqlite_schema WHERE type='trigger' AND tbl_name=? COLLATE NOCASE)
        AND NOT EXISTS(SELECT 1 FROM main.sqlite_schema t JOIN pragma_foreign_key_list(t.name, 'main') fk
                       WHERE t.type='table' AND fk."table"=? COLLATE NOCASE)`,
		table, table, table, table, table, table, table).Row().Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return ErrUnsupported
	}
	return nil
}
