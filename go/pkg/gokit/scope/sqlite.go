package scope

import (
	"slices"
	"strconv"
	"strings"

	jsoniter "github.com/json-iterator/go"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Only names in the trusted schema are ever quoted as identifiers. Client
// selectors become precomputed cN aliases, never SQL text.
type sqlQuery struct {
	pg bool
	*Plan
	columns map[string]string
	args    []any
}

func (s *sqlQuery) param(v any) string {
	s.args = append(s.args, v)
	return "?"
}

func (s *sqlQuery) operand(o *Operand) string {
	var v Value
	switch {
	case o.Constant != nil:
		v = *o.Constant
	case s.fields[o.Key].Column != "":
		return s.columns[o.Key]
	default:
		v = s.facts[o.Key]
	}
	if !v.Many {
		if s.pg {
			return "CAST(" + s.param(v.native()) + " AS " + pgScalar(v.Type) + ")"
		}
		return s.param(v.native())
	}
	// Typed, normalized primitives only. A set occupies one parameter.
	b, _ := jsoniter.Marshal(v.native())
	if s.pg {
		return "CAST(" + s.param(string(b)) + " AS jsonb)"
	}
	return s.param(string(b))
}

var operators = map[string]string{"eq": "=", "ne": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

func (s *sqlQuery) condition(e *Expr) string {
	if e == nil {
		return "TRUE"
	}
	if s.pg && e.Op != "and" && e.Op != "or" && e.Op != "not" {
		return s.pgCondition(e)
	}
	switch e.Op {
	case "not":
		return "(NOT " + s.condition(e.Args[0]) + ")"
	case "and", "or":
		var terms []string
		for _, child := range e.Args {
			terms = append(terms, s.condition(child))
		}
		return "(" + strings.Join(terms, " "+e.Op+" ") + ")"
	case "intersects":
		a := s.operand(e.Left)
		b := s.operand(e.Right)
		return "EXISTS (SELECT 1 FROM json_each(" + a + ") l JOIN json_each(" + b + ") r ON +l.value COLLATE BINARY = +r.value)"
	case "contains":
		// The right set is the outer loop. Bind in SQL order.
		many := s.fields[e.Right.Key].Many
		if e.Right.Constant != nil {
			many = e.Right.Constant.Many
		}
		if many {
			b := s.operand(e.Right)
			a := s.operand(e.Left)
			return "NOT EXISTS (SELECT 1 FROM json_each(" + b + ") r WHERE NOT EXISTS (SELECT 1 FROM json_each(" + a + ") l WHERE +l.value COLLATE BINARY = +r.value))"
		}
		a := s.operand(e.Left)
		b := s.operand(e.Right)
		return "EXISTS (SELECT 1 FROM json_each(" + a + ") l WHERE +l.value COLLATE BINARY = +" + b + ")"
	}
	a := s.operand(e.Left)
	b := s.operand(e.Right)
	return "(+" + a + " COLLATE BINARY " + operators[e.Op] + " +" + b + ")"
}

// Reject wrong SQLite storage classes before comparisons. Unary plus removes
// column affinity, and BINARY overrides case-insensitive table collations.
func validScalar(f Field, x string, json bool) string {
	kind := "typeof(" + x + ")"
	if json {
		kind = "j.type"
	}
	switch f.Type {
	case "integer":
		return kind + "='integer' AND typeof(" + x + ")='integer'"
	case "number":
		return kind + " IN ('integer','real') AND abs(cast(" + x + " AS REAL)) <= 1.7976931348623157e308 AND (typeof(" + x + ") <> 'integer' OR +" + x + " BETWEEN -9007199254740991 AND 9007199254740991)"
	case "boolean":
		if json {
			return kind + " IN ('true','false')"
		}
		return kind + "='integer' AND +" + x + " IN (0,1)"
	case "timestamp":
		return kind + "='text' AND length(" + x + ")=20 AND strftime('%Y-%m-%dT%H:%M:%SZ'," + x + ",'+0 seconds') = +" + x + " COLLATE BINARY"
	}
	check := kind + "='text' AND instr(" + x + ",char(0))=0 AND length(cast(" + x + " AS BLOB))<=65536"
	if f.NonEmpty {
		check += " AND length(" + x + ")>0"
	}
	return check
}

func validColumn(f Field, x string) string {
	if !f.Many {
		return "(" + validScalar(f, x, false) + ")"
	}
	// CASE is essential: json_each must not run on malformed data. Reject
	// Unicode NUL escapes too, since SQLite JSON versions differ on truncation.
	valid := "json_type(" + x + ")='array' AND json_array_length(" + x + ")<=256"
	if f.NonEmpty {
		valid += " AND json_array_length(" + x + ")>0"
	}
	valid += " AND NOT EXISTS (SELECT 1 FROM json_each(" + x + ") j WHERE NOT coalesce((" + validScalar(f, "j.value", true) + "),0))"
	return "(CASE WHEN typeof(" + x + ")='text' AND json_valid(" + x + ") AND instr(" + x + ",'\\u0000')=0 THEN " + valid + " ELSE 0 END)"
}

func anyOf(exprs []string) string {
	if len(exprs) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(exprs, " OR ") + ")"
}

func (s *sqlQuery) matches(use func(Rule) bool) string {
	var terms []string
	for i, r := range s.rules {
		if use(r) {
			terms = append(terms, "r"+strconv.Itoa(i))
		}
	}
	return anyOf(terms)
}

// Field mode is 0 (hidden), 1 (masked), or 2 (clear). Each rN is the
// condition of a single policy rule evaluated against this exact row.
func (s *sqlQuery) mode(k string) string {
	hidden := s.matches(func(r Rule) bool {
		return slices.Contains(r.Hide, k) || r.Deny && (slices.Contains(r.Read, k) || slices.Contains(r.Mask, k))
	})
	mask := s.matches(func(r Rule) bool { return !r.Deny && slices.Contains(r.Mask, k) })
	read := s.matches(func(r Rule) bool { return !r.Deny && slices.Contains(r.Read, k) })
	return "CASE WHEN " + hidden + " THEN 0 WHEN " + mask + " THEN 1 WHEN " + read + " THEN 2 ELSE 0 END"
}

func (s *sqlQuery) modeKey(key string) string { return "p" + s.columns[key][1:] }

func (s *sqlQuery) cte(table string, q Query) string {
	var columns, guards, expressions, modes, visible []string
	// Caller-supplied selectors cannot bypass the type guard by omitting the
	// corresponding field from the projection.
	required := map[string]bool{q.IDKey: true}
	for _, filter := range q.Filters {
		required[filter.Key] = true
	}
	for _, order := range q.Order {
		required[order.Key] = true
	}
	for i, k := range s.Plan.columns {
		f := s.fields[k]
		c := "c" + strconv.Itoa(i)
		s.columns[k] = c
		column := `src."` + f.Column + `"`
		if s.pg && !f.Many && pgScalar(f.Type) == "text" {
			column += ` COLLATE "C"`
		}
		columns = append(columns, column+" AS "+c)
		if s.dependencies[k] || required[k] {
			guards = append(guards, s.valid(f, c))
		}
		mode := s.modeKey(k)
		expr := s.mode(k)
		if q.Export {
			// Keep ordinary read modes for independently granted filter and
			// sort checks. Only presence in the result and its projection
			// require the additional export right.
			modes = append(modes, expr+" AS "+mode)
			mode = "x" + mode
			allow := s.matches(func(r Rule) bool { return !r.Deny && slices.Contains(r.Export, k) })
			deny := s.matches(func(r Rule) bool { return r.Deny && slices.Contains(r.Export, k) })
			expr = "CASE WHEN " + allow + " AND NOT " + deny + " THEN (" + expr + ") ELSE 0 END"
		}
		modes = append(modes, expr+" AS "+mode)
		visible = append(visible, "("+mode+"<>0 AND "+c+" IS NOT NULL)")
	}
	for i, r := range s.rules {
		expressions = append(expressions, s.condition(r.When)+" AS r"+strconv.Itoa(i))
	}
	reject := s.matches(func(r Rule) bool { return r.Deny && r.empty() })
	// All referenced facts are checked before any disjunction, negation or
	// unrelated grant. A row with missing facts is excluded even from counts.
	guard := "TRUE"
	if len(guards) > 0 {
		guard = strings.Join(guards, " AND ")
	}
	return `WITH source_data AS (SELECT ` + strings.Join(columns, ",") + ` FROM ` + s.source(table) + ` src),
 valid AS MATERIALIZED (SELECT * FROM source_data WHERE ` + guard + `),
 matched AS MATERIALIZED (SELECT *,` + strings.Join(expressions, ",") + ` FROM valid),
 permitted AS (SELECT *,` + strings.Join(modes, ",") + ` FROM matched WHERE NOT ` + reject + `),
 visible AS (SELECT * FROM permitted WHERE ` + anyOf(visible) + `) `
}

func (s *sqlQuery) capability(k string, sort bool) (string, error) {
	f := s.fields[k]
	if f.Column == "" || f.Many {
		return "", ErrDenied
	}
	has := func(r Rule) bool {
		if sort {
			return slices.Contains(r.Sort, k)
		}
		return slices.Contains(r.Filter, k)
	}
	allow := s.matches(func(r Rule) bool { return !r.Deny && has(r) })
	if allow == "FALSE" {
		return "", ErrDenied
	}
	deny := s.matches(func(r Rule) bool { return r.Deny && has(r) })
	return "(" + s.modeKey(k) + "=2 AND " + allow + " AND NOT " + deny + ")", nil
}

type selection struct {
	where, order, check string
	args                []any
}

func (s *sqlQuery) selectRows(q Query) (selection, error) {
	var out selection
	var checks, order []string
	where := []string{"TRUE"}
	id := s.fields[q.IDKey]
	if id.Column == "" || id.Many || id.Type != "string" && id.Type != "integer" {
		return out, ErrInvalid
	}
	for _, key := range q.RequireClear {
		if s.fields[key].Column == "" || s.fields[key].Many {
			return out, ErrDenied
		}
		checks = append(checks, s.modeKey(key)+"=2")
	}
	if q.IDs != nil {
		checks = append(checks, s.modeKey(q.IDKey)+"=2")
		var ids []string
		for _, v := range q.IDs {
			n, err := Normalize(Value{Type: id.Type, Values: []string{v}})
			if err != nil || v == "" {
				return out, ErrInvalid
			}
			ids = append(ids, "?")
			out.args = append(out.args, n.native())
		}
		if len(ids) == 0 {
			where = append(where, "FALSE")
		} else {
			where = append(where, s.compare(q.IDKey)+" IN ("+strings.Join(ids, ",")+")")
		}
	}
	for _, filter := range q.Filters {
		check, err := s.capability(filter.Key, false)
		if err != nil {
			return out, err
		}
		checks = append(checks, check)
		f := s.fields[filter.Key]
		n, err := f.accept(filter.Value)
		if err != nil || !comparable(f.Type, filter.Op) {
			return out, ErrInvalid
		}
		where = append(where, s.compare(filter.Key)+" "+operators[filter.Op]+" ?")
		out.args = append(out.args, n.native())
	}
	for _, o := range q.Order {
		check, err := s.capability(o.Key, true)
		if err != nil {
			return out, err
		}
		checks = append(checks, check)
		dir := " ASC"
		if o.Desc {
			dir = " DESC"
		}
		order = append(order, s.compare(o.Key)+dir)
	}
	order = append(order, s.compare(q.IDKey)+" ASC")
	out.where = " WHERE " + strings.Join(where, " AND ")
	out.order = " ORDER BY " + strings.Join(order, ",")
	if len(checks) > 0 {
		out.check = " WHERE NOT (" + strings.Join(checks, " AND ") + ")"
	}
	return out, nil
}

// Query runs on an approved business table, with an application-verified ID
// and column mapping. Caller filters only narrow the permitted set. Recheck
// the authoritative plan after this call and before exposing the result.
func (p *Plan) Query(db *gorm.DB, table string, q Query) (Result, error) {
	if p == nil || p.digest == "" || !identifier.MatchString(table) ||
		len(q.IDs) > 100 || len(q.RequireClear) > 128 || len(q.Fields) > 128 || len(q.Filters) > 16 || len(q.Order) > 8 ||
		q.Limit < 0 || q.Limit > 1000 || q.Offset < 0 || q.Offset > 1000000 {
		return Result{}, ErrInvalid
	}
	if db == nil || db.Config == nil || db.Dialector == nil || (db.Dialector.Name() != "sqlite" && db.Dialector.Name() != "postgres") || db.DryRun {
		return Result{}, ErrUnsupported
	}
	if q.Limit == 0 {
		q.Limit = 100
	}
	s := &sqlQuery{Plan: p, pg: db.Dialector.Name() == "postgres", columns: make(map[string]string)}
	cte := s.cte(table, q)
	sel, err := s.selectRows(q)
	if err != nil {
		return Result{}, err
	}
	fields := q.Fields
	if q.Export {
		allowed := p.Exportable()
		if len(allowed) == 0 {
			return Result{}, ErrDenied
		}
		if len(fields) == 0 {
			fields = allowed
		}
		for _, key := range fields {
			if !slices.Contains(allowed, key) {
				return Result{}, ErrDenied
			}
		}
	}
	if len(fields) == 0 {
		fields = p.columns
	}
	projection := make([]string, 0, len(fields)*2)
	seen := make(map[string]bool)
	for _, k := range fields {
		f := s.fields[k]
		if f.Column == "" || seen[k] {
			return Result{}, ErrDenied
		}
		seen[k] = true
		mode := s.modeKey(k)
		if q.Export {
			mode = "x" + mode
		}
		c := s.columns[k]
		// No hidden or masked value is materialized in an application row.
		projection = append(projection, "CASE WHEN "+c+" IS NULL THEN 0 WHEN "+mode+"=0 THEN 0 WHEN NOT coalesce("+s.valid(f, c)+",FALSE) THEN -1 ELSE "+mode+" END",
			"CASE WHEN "+mode+"=2 THEN "+c+" END")
	}
	var result Result
	err = ReadSnapshot(db.Session(&gorm.Session{NewDB: true, Logger: logger.Discard}), func(tx *gorm.DB) error {
		if s.pg {
			if err := CheckPostgres(tx, table, p.fields, false); err != nil {
				return err
			}
		}
		// Check on the full readable set, before user filters, to avoid testing
		// hypotheses about rows on which the requested operation is forbidden.
		if sel.check != "" {
			var blocked bool
			if err := tx.Raw(cte+"SELECT EXISTS(SELECT 1 FROM visible"+sel.check+")", s.args...).Row().Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				return ErrDenied
			}
		}
		args := append(slices.Clone(s.args), sel.args...)
		if err := tx.Raw(cte+"SELECT count(*) FROM visible"+sel.where, args...).Row().Scan(&result.Total); err != nil {
			return err
		}
		selectSQL := cte + "SELECT " + strings.Join(projection, ",") + " FROM visible" + sel.where + sel.order + " LIMIT ? OFFSET ?"
		rows, err := tx.Raw(selectSQL, append(args, q.Limit, q.Offset)...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			values := make([]any, len(projection))
			dest := make([]any, len(values))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			row := make(map[string]any)
			for i, key := range fields {
				switch values[2*i] {
				case int64(0):
				case int64(1):
					row[key] = "***"
				case int64(2):
					value, err := decodeSQL(p.fields[key], values[2*i+1])
					if err != nil {
						return err
					}
					row[key] = value
				default:
					return ErrMissing
				}
			}
			result.Rows = append(result.Rows, row)
		}
		return rows.Err()
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func decodeSQL(f Field, value any) (any, error) {
	if !f.Many {
		switch f.Type {
		case "boolean":
			if n, ok := value.(int64); ok {
				return n == 1, nil
			}
			if b, ok := value.(bool); ok {
				return b, nil
			}
			return nil, ErrMissing
		case "number":
			if n, ok := value.(int64); ok {
				return float64(n), nil
			}
		}
		return value, nil
	}
	if b, ok := value.([]byte); ok {
		value = string(b)
	}
	raw, ok := value.(string)
	if !ok {
		return nil, ErrMissing
	}
	var elements []jsoniter.RawMessage
	if err := jsoniter.UnmarshalFromString(raw, &elements); err != nil {
		return nil, ErrMissing
	}
	v := Value{Type: f.Type, Many: true}
	for _, element := range elements {
		var s string
		switch f.Type {
		case "string", "enum", "timestamp":
			if err := jsoniter.Unmarshal(element, &s); err != nil {
				return nil, ErrMissing
			}
		default:
			s = string(element)
		}
		v.Values = append(v.Values, s)
	}
	n, err := f.accept(v)
	if err != nil {
		return nil, ErrMissing
	}
	return n.native(), nil
}

// Exportable lists possible output fields for schema negotiation only.
// Query with Export=true intersects read and export rights on each row.
func (p *Plan) Exportable() []string {
	var out []string
	for _, k := range p.columns {
		read, export := false, false
		for _, r := range p.rules {
			if !r.Deny {
				read = read || slices.Contains(r.Read, k) || slices.Contains(r.Mask, k)
				export = export || slices.Contains(r.Export, k)
			}
		}
		if read && export {
			out = append(out, k)
		}
	}
	return out
}
