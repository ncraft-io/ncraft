package scope

import (
	"database/sql"
	"gorm.io/gorm"
	"strings"
)

// ReadSnapshot keeps the eligibility check, totals, pages and related
// lookups on a single snapshot. Never change an existing transaction's level.
func ReadSnapshot(db *gorm.DB, read func(*gorm.DB) error) error {
	if db.Dialector.Name() == "sqlite" {
		return db.Transaction(read)
	}
	if db.Dialector.Name() != "postgres" {
		return ErrUnsupported
	}
	if _, ok := db.Statement.ConnPool.(gorm.TxCommitter); ok {
		var level string
		if err := db.Raw("SHOW transaction_isolation").Row().Scan(&level); err != nil {
			return err
		}
		if level != "repeatable read" && level != "serializable" {
			return ErrUnsupported
		}
		return read(db)
	}
	return db.Transaction(read, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

// CheckPostgres binds a scope to an ordinary table in public. Lock the
// relation before checking metadata so DDL cannot retarget an approved plan.
// Only the server's physical schema is accepted, never a search_path alias.
func CheckPostgres(tx *gorm.DB, table string, fields Schema, write bool) error {
	if tx.Dialector.Name() != "postgres" || !identifier.MatchString(table) || len(table) > 63 {
		return ErrUnsupported
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return ErrUnsupported
	}
	if err := tx.Exec(`LOCK TABLE ONLY public."` + table + `" IN ACCESS SHARE MODE`).Error; err != nil {
		return err
	}
	var cols []struct {
		Name, Kind string
		PK         bool
	}
	err := tx.Raw(`SELECT a.attname AS name, t.typname AS kind, coalesce(a.attnum=i.indkey[0],false) AS pk
 FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_catalog.pg_index i ON i.indrelid=c.oid AND i.indisprimary AND i.indnkeyatts=1 AND i.indisvalid
 JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 JOIN pg_catalog.pg_type t ON t.oid=a.atttypid AND t.typnamespace='pg_catalog'::regnamespace
 WHERE n.nspname='public' AND c.relname=? AND c.relkind='r' AND NOT c.relispartition
 AND NOT c.relrowsecurity AND NOT c.relhassubclass AND NOT c.relhasrules
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits h WHERE h.inhrelid=c.oid)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_attribute x WHERE x.attrelid=c.oid AND x.attgenerated<>'')
 AND (NOT ? OR NOT EXISTS (SELECT 1 FROM pg_catalog.pg_trigger tr WHERE tr.tgrelid=c.oid))`, table, write).Scan(&cols).Error
	if err != nil {
		return err
	}
	physical := map[string]string{}
	for _, c := range cols {
		if c.PK != (c.Name == "id") {
			return ErrUnsupported
		}
		physical[c.Name] = c.Kind
	}
	if physical["id"] == "" {
		return ErrUnsupported
	}
	for _, f := range fields {
		if f.Column == "" {
			continue
		}
		kind := physical[f.Column]
		if !identifier.MatchString(f.Column) || len(f.Column) > 63 {
			return ErrUnsupported
		}
		valid := false
		switch {
		case f.Many:
			valid = kind == "jsonb" && (f.Type == "string" || f.Type == "enum")
		case f.Type == "boolean":
			valid = kind == "bool"
		case f.Type == "number":
			valid = kind == "float8"
		case f.Type == "integer":
			valid = kind == "int8" || kind == "int4" || kind == "int2"
		case f.Type == "string" || f.Type == "enum" || f.Type == "timestamp":
			valid = kind == "text" || kind == "varchar"
		}
		if !valid {
			return ErrUnsupported
		}
	}
	if write {
		for _, k := range []string{"status", "reviewer_id", "company_id"} {
			if physical[k] != "" && fields[k].Column != k {
				return ErrUnsupported
			}
		}
	}
	return nil
}

func (s *sqlQuery) source(table string) string {
	if s.pg {
		return `ONLY public."` + table + `"`
	}
	return `main."` + table + `"`
}
func (s *sqlQuery) compare(k string) string {
	if s.pg {
		return s.columns[k]
	}
	return "+" + s.columns[k] + " COLLATE BINARY"
}
func (s *sqlQuery) valid(f Field, x string) string {
	if !s.pg {
		return validColumn(f, x)
	}
	check := x + " IS NOT NULL"
	switch {
	case f.Many:
		min := "0"
		if f.NonEmpty {
			min = "1"
		}
		check += " AND CASE WHEN jsonb_typeof(" + x + ")='array' THEN jsonb_array_length(" + x + ") BETWEEN " + min + " AND 256 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(" + x + ") AS j WHERE jsonb_typeof(j)<>'string' OR octet_length(j #>> '{}')>65536) ELSE FALSE END"
	case f.Type == "number":
		check += " AND abs(" + x + ") <= '1.7976931348623157e308'::float8"
	case f.Type == "timestamp":
		check += " AND " + x + ` ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$' AND pg_catalog.pg_input_is_valid(` + x + `,'timestamp with time zone')`
	case f.Type == "string" || f.Type == "enum":
		check += " AND octet_length(" + x + ")<=65536"
		if f.NonEmpty {
			check += " AND length(" + x + ")>0"
		}
	}
	return "(" + check + ")"
}

func pgScalar(typ string) string {
	switch typ {
	case "integer":
		return "bigint"
	case "number":
		return "float8"
	case "boolean":
		return "boolean"
	}
	return "text"
}
func (s *sqlQuery) pgCondition(e *Expr) string {
	a, b := s.operand(e.Left), s.operand(e.Right)
	switch e.Op {
	case "intersects":
		return "EXISTS (SELECT 1 FROM jsonb_array_elements(" + a + ") AS l JOIN jsonb_array_elements(" + b + ") AS r ON l.value=r.value)"
	case "contains":
		many := s.fields[e.Right.Key].Many
		if e.Right.Constant != nil {
			many = e.Right.Constant.Many
		}
		if !many {
			b = "jsonb_build_array(" + b + ")"
		}
		return "(" + a + " @> " + b + ")"
	}
	return "(" + strings.Join([]string{a, operators[e.Op], b}, " ") + ")"
}
