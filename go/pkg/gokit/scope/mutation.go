package scope

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	jsoniter "github.com/json-iterator/go"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var ErrConflict = errors.New("record changed")

// A nil patch value is an explicit SQL NULL, absence means leave untouched.
// Initial contains only fields supplied by the trusted application at create.
type Mutation struct {
	ID       string
	Create   bool
	Revision int64
	Patch    map[string]*Value
	Initial  Facts
}
type MutationGuard func(before, after Facts) error

// ScalarValue preserves exact scalar types. Values decoded from HTTP must
// not change type by implicit string, zero-value or floating-point coercion.
func ScalarValue(kind string, raw any) (Value, error) {
	var s string
	switch x := raw.(type) {
	case string:
		if kind != "string" && kind != "timestamp" && kind != "enum" {
			return Value{}, ErrInvalid
		}
		s = x
	case bool:
		if kind != "boolean" {
			return Value{}, ErrInvalid
		}
		s = strconv.FormatBool(x)
	case int64:
		if kind != "integer" && (kind != "number" || x > 9007199254740991 || x < -9007199254740991) {
			return Value{}, ErrInvalid
		}
		s = strconv.FormatInt(x, 10)
	case float64:
		if kind != "number" {
			return Value{}, ErrInvalid
		}
		s = strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return Value{}, ErrInvalid
	}
	return Normalize(Value{Type: kind, Values: []string{s}})
}

func (p *Plan) fetch(tx *gorm.DB, table, id string) (Facts, error) {
	s := sqlQuery{pg: tx.Dialector.Name() == "postgres"}
	var selectCols []string
	for _, k := range p.columns {
		x := "src.\"" + p.fields[k].Column + "\""
		selectCols = append(selectCols, "CASE WHEN "+x+" IS NULL THEN 0 WHEN "+s.valid(p.fields[k], x)+" THEN 1 ELSE -1 END", x)
	}
	vs := make([]any, len(selectCols))
	dest := make([]any, len(vs))
	for i := range vs {
		dest[i] = &vs[i]
	}
	stmt := "SELECT " + strings.Join(selectCols, ",") + " FROM " + s.source(table) + " src WHERE "
	if s.pg {
		stmt += `src.id COLLATE "C"=? FOR UPDATE`
	} else {
		stmt += "+src.id COLLATE BINARY=?"
	}
	if err := tx.Raw(stmt, id).Row().Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDenied
		}
		return nil, err
	}
	out := Facts{}
	for i, k := range p.columns {
		if vs[2*i] == int64(0) {
			continue
		}
		if vs[2*i] != int64(1) {
			return nil, ErrMissing
		}
		f := p.fields[k]
		v, err := decodeSQL(f, vs[2*i+1])
		if err != nil {
			return nil, err
		}
		if f.Many {
			val := Value{Type: f.Type, Many: true}
			for _, n := range v.([]any) {
				val.Values = append(val.Values, fmt.Sprint(n))
			}
			out[k], err = f.accept(val)
		} else {
			out[k], err = ScalarValue(f.Type, v)
		}
		if err != nil {
			return nil, ErrMissing
		}
	}
	return out, nil
}

func (p *Plan) writable(row Facts, change Mutation) error {
	facts, err := p.bind(row)
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, rule := range p.rules {
		if !rule.When.match(facts) {
			continue
		}
		if rule.Deny && rule.empty() {
			return ErrDenied
		}
		keys := rule.Update
		if change.Create {
			keys = rule.Create
		}
		for _, k := range keys {
			if _, present := change.Patch[k]; present && rule.Deny {
				return ErrDenied
			}
			if !rule.Deny {
				allowed[k] = true
			}
		}
	}
	for k := range change.Patch {
		if !allowed[k] {
			return ErrDenied
		}
	}
	return p.visibleVersion(row)
}

func (p *Plan) visibleVersion(row Facts) error {
	projected, masked, ok, err := p.ProjectDetails(row)
	if err != nil {
		return err
	}
	if !ok || projected["id"].Type == "" || projected["revision"].Type == "" || slices.Contains(masked, "id") || slices.Contains(masked, "revision") {
		return ErrDenied
	}
	return nil
}

func (p *Plan) writeTx(tx *gorm.DB, table string) (*gorm.DB, error) {
	if p == nil || p.digest == "" || !identifier.MatchString(table) {
		return nil, ErrInvalid
	}
	if tx == nil || tx.Config == nil || tx.Dialector == nil || (tx.Dialector.Name() != "sqlite" && tx.Dialector.Name() != "postgres") || tx.DryRun || tx.Statement == nil {
		return nil, ErrUnsupported
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return nil, ErrUnsupported
	}
	tx = tx.Session(&gorm.Session{NewDB: true, Logger: logger.Discard})
	dialect := sqlQuery{pg: tx.Dialector.Name() == "postgres"}
	if dialect.pg {
		if err := CheckPostgres(tx, table, p.fields, true); err != nil {
			return nil, err
		}
	}
	if f := p.fields["id"]; f.Column != "id" || f.Many || f.Type != "string" {
		return nil, ErrUnsupported
	}
	if f := p.fields["revision"]; f.Column != "revision" || f.Many || f.Type != "integer" {
		return nil, ErrUnsupported
	}
	return tx, nil
}

// Mutate requires an existing application transaction. The owner must roll
// back on error, recheck the authority before commit and never forward an
// unfiltered result. No missing update can turn into an insert.
func (p *Plan) Mutate(tx *gorm.DB, table string, change Mutation, guard MutationGuard) error {
	if change.ID == "" || len(change.Patch) == 0 || len(change.Patch) > 128 {
		return ErrInvalid
	}
	if guard == nil {
		return ErrUnsupported
	}
	tx, err := p.writeTx(tx, table)
	if err != nil {
		return err
	}
	dialect := sqlQuery{pg: tx.Dialector.Name() == "postgres"}
	if change.Revision == math.MaxInt64 || change.Revision < 0 || change.Create != (change.Revision == 0) || !change.Create && len(change.Initial) > 0 {
		return ErrInvalid
	}
	var before Facts
	if !change.Create {
		before, err = p.fetch(tx, table, change.ID)
		if err != nil {
			return err
		}
		if err := p.writable(before, change); err != nil {
			return err
		}
		if before["revision"].native() != change.Revision {
			return ErrConflict
		}
	}
	after := Facts{}
	maps.Copy(after, before)
	changes := map[string]any{}
	set := func(k string, val *Value) error {
		f := p.fields[k]
		if f.Column == "" {
			return ErrDenied
		}
		if val == nil {
			if f.NonEmpty {
				return ErrDenied
			}
			delete(after, k)
			changes[f.Column] = nil
			return nil
		}
		normalized, err := f.accept(*val)
		if err != nil {
			return ErrInvalid
		}
		after[k] = normalized
		if normalized.Many {
			changes[f.Column], err = jsoniter.MarshalToString(normalized.native())
		} else {
			changes[f.Column] = normalized.native()
		}
		return err
	}
	for k, v := range change.Initial {
		if k == "id" || k == "revision" {
			return ErrDenied
		}
		if err := set(k, &v); err != nil {
			return err
		}
	}
	for k, v := range change.Patch {
		if _, system := change.Initial[k]; system || k == "id" || k == "revision" {
			return ErrDenied
		}
		if err := set(k, v); err != nil {
			return err
		}
	}
	if change.Create {
		if err := set("id", &Value{Type: "string", Values: []string{change.ID}}); err != nil {
			return err
		}
	}
	if err := set("revision", &Value{Type: "integer", Values: []string{strconv.FormatInt(change.Revision+1, 10)}}); err != nil {
		return err
	}
	if err := p.writable(after, change); err != nil {
		return err
	}
	if err := guard(before, after); err != nil {
		return err
	}
	cols := slices.Sorted(maps.Keys(changes))
	names := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, k := range cols {
		names[i] = "\"" + k + "\""
		args[i] = changes[k]
	}
	target := dialect.source(table)
	var stmt string
	if change.Create {
		if dialect.pg {
			target = strings.TrimPrefix(target, "ONLY ")
		}
		stmt = "INSERT INTO " + target + " (" + strings.Join(names, ",") + ") VALUES (" + strings.Repeat("?,", len(cols)-1) + "?) ON CONFLICT(id) DO NOTHING"
	} else {
		stmt = "UPDATE " + target + " SET " + strings.Join(names, "=?,") + "=? WHERE +id COLLATE BINARY=? AND revision=?"
		if dialect.pg {
			stmt = "UPDATE " + target + " SET " + strings.Join(names, "=?,") + "=? WHERE " + `id COLLATE "C"=? AND revision=?`
		}
		args = append(args, change.ID, change.Revision)
	}
	res := tx.Exec(stmt, args...)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrConflict
	}
	stored, err := p.fetch(tx, table, change.ID)
	if err != nil {
		return err
	}
	if !maps.EqualFunc(stored, after, func(a, b Value) bool { return a.Type == b.Type && a.Many == b.Many && slices.Equal(a.Values, b.Values) }) {
		return ErrConflict
	}
	return nil
}
