package scope

import (
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Aggregate requires explicit authorization on the measured field. A
// grouping key must also be usable as an unmasked filter on every visible
// row. Test permissions before applying user filters to avoid inference.
type Aggregate struct {
	Key       string
	Functions []string
	Groups    []string
}

func (p *Plan) Aggregate(db *gorm.DB, table string, q Query, a Aggregate) ([]map[string]any, error) {
	if p == nil || p.digest == "" || !identifier.MatchString(table) || len(q.Filters) > 16 || len(a.Groups) > 8 || len(a.Functions) == 0 || len(a.Functions) > 5 {
		return nil, ErrInvalid
	}
	if db == nil || db.Config == nil || db.Dialector == nil || (db.Dialector.Name() != "sqlite" && db.Dialector.Name() != "postgres") || db.DryRun || q.IDs != nil || q.Export || len(q.Fields)+len(q.Order)+len(q.RequireClear) != 0 || q.Offset != 0 || q.Limit != 0 {
		return nil, ErrUnsupported
	}
	s := &sqlQuery{Plan: p, pg: db.Dialector.Name() == "postgres", columns: map[string]string{}}
	cte := s.cte(table, q)
	sel, err := s.selectRows(q)
	if err != nil {
		return nil, err
	}
	var selectList, groupBy, checks, keys []string
	for _, key := range append(slices.Clone(a.Groups), a.Key) {
		f := s.fields[key]
		if f.Many || f.Column == "" {
			return nil, ErrDenied
		}
		allow := s.matches(func(r Rule) bool { return !r.Deny && slices.Contains(r.Aggregate, key) })
		deny := s.matches(func(r Rule) bool { return r.Deny && slices.Contains(r.Aggregate, key) })
		if allow == "FALSE" {
			return nil, ErrDenied
		}
		c := s.columns[key]
		checks = append(checks, "("+s.modeKey(key)+"=2 AND "+allow+" AND NOT "+deny+" AND ("+c+" IS NULL OR coalesce("+s.valid(f, c)+",FALSE)))")
	}
	for _, group := range a.Groups {
		check, err := s.capability(group, false)
		if err != nil {
			return nil, err
		}
		if slices.Contains(keys, group) {
			return nil, ErrInvalid
		}
		checks = append(checks, check)
		groupBy = append(groupBy, s.compare(group))
		selectList = append(selectList, s.columns[group])
		keys = append(keys, group)
	}
	for _, fun := range a.Functions {
		switch fun {
		case "sum", "avg":
			if f := s.fields[a.Key]; f.Type != "integer" && f.Type != "number" {
				return nil, ErrInvalid
			}
		case "min", "max", "count":
		default:
			return nil, ErrInvalid
		}
		if slices.Contains(keys, fun) {
			return nil, ErrInvalid
		}
		keys = append(keys, fun)
		expr := fun + "(" + s.compare(a.Key) + ")"
		if s.pg {
			if fun == "avg" {
				expr += "::float8"
			}
			if fun == "sum" && s.fields[a.Key].Type == "integer" {
				expr += "::bigint"
			}
			if s.fields[a.Key].Type == "boolean" && (fun == "min" || fun == "max") {
				return nil, ErrUnsupported
			}
		}
		selectList = append(selectList, expr)
	}
	statement := cte + "SELECT " + strings.Join(selectList, ",") + " FROM visible" + sel.where
	if len(groupBy) > 0 {
		by := strings.Join(groupBy, ",")
		statement += " GROUP BY " + by + " ORDER BY " + by + " LIMIT 1001"
	}
	var result []map[string]any
	err = ReadSnapshot(db.Session(&gorm.Session{NewDB: true, Logger: logger.Discard}), func(tx *gorm.DB) error {
		if s.pg {
			if err := CheckPostgres(tx, table, p.fields, false); err != nil {
				return err
			}
		}
		for _, check := range []string{sel.check, " WHERE NOT (" + strings.Join(checks, " AND ") + ")"} {
			if check == "" {
				continue
			}
			var blocked bool
			if err := tx.Raw(cte+"SELECT EXISTS(SELECT 1 FROM visible"+check+")", s.args...).Row().Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				return ErrDenied
			}
		}
		rows, err := tx.Raw(statement, append(slices.Clone(s.args), sel.args...)...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(result) >= 1000 {
				return ErrUnsupported
			}
			vs := make([]any, len(keys))
			dst := make([]any, len(keys))
			for i := range vs {
				dst[i] = &vs[i]
			}
			if err := rows.Scan(dst...); err != nil {
				return err
			}
			obj := map[string]any{}
			for i, k := range keys {
				if vs[i] != nil && i < len(a.Groups) {
					vs[i], err = decodeSQL(s.fields[k], vs[i])
					if err != nil {
						return err
					}
				}
				obj[k] = vs[i]
			}
			result = append(result, obj)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
