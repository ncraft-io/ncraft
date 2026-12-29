package scope_test

import (
	"errors"
	"testing"

	jsoniter "github.com/json-iterator/go"
	. "github.com/ncraft-io/ncraft/go/pkg/gokit/scope"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
)

func database(t *testing.T, statement string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.New(sqlite.Config{DriverName: "sqlite", DSN: ":memory:"}), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	require.NoError(t, db.Exec(statement).Error)
	return db
}

func text(v string) Value                 { return Value{Type: "string", Values: []string{v}} }
func set(v ...string) Value               { return Value{Type: "string", Values: v, Many: true} }
func key(k string) *Operand               { return &Operand{Key: k} }
func literal(v Value) *Operand            { return &Operand{Constant: &v} }
func pair(op string, l, r *Operand) *Expr { return &Expr{Op: op, Left: l, Right: r} }
func group(op string, e ...*Expr) *Expr   { return &Expr{Op: op, Args: e} }

func compile(t *testing.T, s Schema, facts Facts, rules []Rule) *Plan {
	t.Helper()
	require.NoError(t, Validate(s, rules))
	data, err := jsoniter.Marshal(rules)
	require.NoError(t, err)
	var back []Rule
	require.NoError(t, jsoniter.Unmarshal(data, &back))
	p, err := Compile("v1", s, facts, back)
	require.NoError(t, err)
	return p
}

func TestSetSemantics(t *testing.T) {
	db := database(t, `CREATE TABLE sample(id TEXT PRIMARY KEY, a TEXT, b TEXT, c TEXT)`)
	require.NoError(t, db.Exec(`INSERT INTO sample VALUES ('x','["结构","电气"]','["建筑","结构"]','["结构"]')`).Error)
	schema := Schema{"id": {Type: "string", Column: "id"}}
	for _, k := range []string{"a", "b", "c"} {
		schema[k] = Field{Type: "string", Many: true, Column: k}
	}
	row := Facts{"id": text("x"), "a": set("结构", "电气"), "b": set("建筑", "结构"), "c": set("结构")}
	a, b, c := key("a"), key("b"), key("c")
	empty := literal(set())
	for _, tt := range []struct {
		expr *Expr
		yes  bool
	}{
		{pair("contains", a, literal(text("结构"))), true},
		{pair("contains", a, c), true},
		{pair("contains", c, a), false},
		{pair("contains", a, b), false},
		{pair("intersects", a, b), true},
		{pair("contains", a, literal(set("电气", "结构", "结构"))), true},
		{group("not", pair("contains", a, literal(text("暖通")))), true},
		{group("not", pair("intersects", c, literal(set("建筑")))), true},
		{pair("contains", a, empty), true},
		{pair("contains", empty, empty), true},
		{pair("contains", empty, literal(text("结构"))), false},
		{pair("intersects", empty, empty), false},
		{pair("contains", literal(set("电气", "结构")), literal(set("电气"))), true},
		{pair("intersects", literal(set("电气", "结构")), literal(set("建筑"))), false},
	} {
		p := compile(t, schema, nil, []Rule{{When: tt.expr, Read: []string{"id"}}})
		_, ok, err := p.Project(row)
		require.NoError(t, err)
		require.Equal(t, tt.yes, ok)
		results, err := p.Query(db, "sample", Query{IDKey: "id"})
		require.NoError(t, err)
		require.Equal(t, tt.yes, results.Total == 1)
		rows, err := p.Candidates([]Facts{row})
		require.NoError(t, err)
		require.Equal(t, tt.yes, len(rows) == 1)
		_, ok, err = p.Recheck(p.Digest(), row)
		require.NoError(t, err)
		require.Equal(t, tt.yes, ok)
	}
	for _, bad := range []*Expr{
		pair("contains", literal(text("结构")), c),
		pair("intersects", a, literal(text("结构"))),
		pair("contains", a, literal(Value{Type: "integer", Values: []string{"1"}})),
		pair("contains", a, key("miss")),
		pair("in", a, b), pair("not_in", a, b), pair("subset_of", a, b),
		pair("Contains", a, c), pair("ge", key("id"), key("id")),
		pair("eq", key("id"), &Operand{Key: "id", Constant: &Value{Type: "string", Values: []string{"1"}}}),
		group("not", nil), group("or"),
	} {
		require.Error(t, Validate(schema, []Rule{{Read: []string{"id"}, When: bad}}))
	}
}

func TestMissingBlocksBeforeNotAndOr(t *testing.T) {
	schema := Schema{"id": {Type: "string", Column: "id"}, "areas": {Type: "string", Many: true, Column: "areas", NonEmpty: true}, "subject.areas": {Type: "string", Many: true, NonEmpty: true}}
	tree := group("or", pair("eq", key("id"), literal(text("a"))), group("not", pair("intersects", key("subject.areas"), key("areas"))))
	rules := []Rule{{Read: []string{"id"}}, {Read: []string{"areas"}, When: tree}}
	for _, bad := range []Facts{nil, {"subject.areas": set()}, {"subject.areas": text("x")}, {"subject.areas": set("")}} {
		_, err := Compile("v1", schema, bad, rules)
		require.ErrorIs(t, err, ErrMissing)
	}
	p := compile(t, schema, Facts{"subject.areas": set("x")}, rules)
	for _, row := range []Facts{{"id": text("a")}, {"id": text("a"), "areas": set()}, {"id": text("a"), "areas": text("x")}} {
		_, ok, err := p.Project(row)
		require.False(t, ok)
		require.ErrorIs(t, err, ErrMissing)
	}
	db := database(t, "CREATE TABLE sample(id TEXT, areas TEXT)")
	for _, v := range []any{nil, `[""]`, `[]`, `"x"`, `{}`, `[0,"x"]`, `null`, `invalid`, `[["x"]]`, `[null]`, `["x"]`} {
		require.NoError(t, db.Exec("INSERT INTO sample VALUES (?,?)", "a", v).Error)
	}
	got, err := p.Query(db, "sample", Query{IDKey: "id"})
	require.NoError(t, err)
	require.EqualValues(t, 1, got.Total)
	require.Len(t, got.Rows, 1)
}

func TestFieldPairingAndFilters(t *testing.T) {
	db := database(t, "CREATE TABLE people(id TEXT PRIMARY KEY, name TEXT COLLATE NOCASE, company TEXT COLLATE NOCASE, department TEXT, phone TEXT, private TEXT)")
	for _, row := range [][]any{
		{"1", "Amy", "X", "a", "100", "s1"},
		{"2", "Jim", "X", "b", "200", "s2"},
		{"3", "Joe", "X", "a", "300", "s3"},
		{"4", "Bob", "x", "a", "400", "s4"},
		{"5", "Sue", "X", "a", "500", "s5"},
	} {
		require.NoError(t, db.Exec("INSERT INTO people VALUES(?,?,?,?,?,?)", row...).Error)
	}
	schema := Schema{"subject.company": {Type: "string"}}
	for _, k := range []string{"id", "name", "company", "phone", "department"} {
		schema[k] = Field{Type: "string", Column: k}
	}
	same := pair("eq", key("subject.company"), key("company"))
	eq := func(k, v string) *Expr { return pair("eq", key(k), literal(text(v))) }
	rules := []Rule{
		{When: same, Read: []string{"id", "name"}, Filter: []string{"name"}, Sort: []string{"name"}},
		{When: group("and", same, eq("department", "a")), Read: []string{"phone"}, Filter: []string{"phone"}},
		{When: eq("id", "3"), Mask: []string{"phone"}},
		{Deny: true, When: eq("id", "5")},
	}
	p := compile(t, schema, Facts{"subject.company": text("X")}, rules)
	qb := Query{IDKey: "id", Fields: []string{"id", "name", "phone"}}
	data, err := p.Query(db, "people", qb)
	require.NoError(t, err)
	require.EqualValues(t, 3, data.Total)
	require.Equal(t, []map[string]any{
		{"id": "1", "name": "Amy", "phone": "100"},
		{"id": "2", "name": "Jim"},
		{"id": "3", "name": "Joe", "phone": "***"},
	}, data.Rows)
	qb.Limit = 1
	qb.Offset = 1
	qb.Order = []Order{{Key: "name", Desc: true}}
	data, err = p.Query(db, "people", qb)
	require.NoError(t, err)
	require.EqualValues(t, 3, data.Total)
	require.Equal(t, "Jim", data.Rows[0]["name"])
	qb = Query{IDKey: "id", IDs: []string{"4", "5", "404"}}
	data, err = p.Query(db, "people", qb)
	require.NoError(t, err)
	require.Zero(t, data.Total)
	qb = Query{IDKey: "id", Filters: []Filter{{Key: "name", Op: "eq", Value: text("Amy")}}}
	data, err = p.Query(db, "people", qb)
	require.NoError(t, err)
	require.EqualValues(t, 1, data.Total)
	for _, val := range []string{"amy", `x' OR 1=1 --`} {
		qb.Filters[0].Value = text(val)
		data, err = p.Query(db, "people", qb)
		require.NoError(t, err)
		require.Zero(t, data.Total)
	}
	for _, q := range []Query{
		{IDKey: "id", Filters: []Filter{{Key: "phone", Op: "eq", Value: text("200")}}},
		{IDKey: "id", Order: []Order{{Key: "phone"}}},
		{IDKey: "id", Fields: []string{"secret"}},
		{IDKey: "id", Fields: []string{"subject.company"}},
		{IDKey: "id", Order: []Order{{Key: "name DESC"}}},
	} {
		_, err = p.Query(db, "people", q)
		require.True(t, errors.Is(err, ErrDenied))
	}
	_, err = p.Query(db, "people WHERE 1", qb)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestEditionsAndVersionBoundCache(t *testing.T) {
	db := database(t, "CREATE TABLE editions(id TEXT PRIMARY KEY, area TEXT, model INTEGER, company TEXT, project TEXT)")
	schema := Schema{
		"id":               {Type: "string", Column: "id"},
		"area":             {Type: "string", Column: "area", Many: true, NonEmpty: true},
		"company":          {Type: "string", Column: "company", NonEmpty: true},
		"project":          {Type: "string", Column: "project", NonEmpty: true},
		"model":            {Type: "boolean", Column: "model"},
		"subject.areas":    {Type: "string", Many: true, NonEmpty: true},
		"subject.projects": {Type: "string", Many: true, NonEmpty: true},
	}
	facts := Facts{"subject.areas": set("结构"), "subject.projects": set("p")}
	var rows []Facts
	for _, v := range []struct {
		id               string
		areas            []string
		model            bool
		company, project string
	}{
		{"甲", []string{"结构"}, true, "A", "p"},
		{"乙", []string{"建筑", "结构"}, false, "A", "p"},
		{"丙", []string{"建筑"}, true, "A", "p"},
		{"丁", []string{"建筑", "结构", "电气"}, true, "A", "p"},
		{"戊", []string{"建筑", "给排水"}, true, "A", "p"},
		{"跨公司", []string{"结构"}, true, "B", "p"},
		{"其他项目", []string{"结构"}, true, "A", "q"},
	} {
		area, err := jsoniter.MarshalToString(v.areas)
		require.NoError(t, err)
		require.NoError(t, db.Exec("INSERT INTO editions VALUES (?,?,?,?,?)", v.id, area, v.model, v.company, v.project).Error)
		rows = append(rows, Facts{"id": text(v.id), "area": set(v.areas...), "company": text(v.company), "project": text(v.project), "model": {Type: "boolean", Values: []string{map[bool]string{true: "true", false: "false"}[v.model]}}})
	}
	within := group("and",
		pair("eq", key("company"), literal(text("A"))),
		pair("contains", key("subject.projects"), key("project")),
		pair("intersects", key("subject.areas"), key("area")))
	rules := []Rule{{Deny: true, When: group("not", within)}, {Read: []string{"id"}}}
	var previous string
	for _, expected := range [][]string{{"甲", "乙", "丁"}, {"甲", "丁"}} {
		p := compile(t, schema, facts, rules)
		if previous != "" {
			_, ok, err := p.Recheck(previous, rows[0])
			require.ErrorIs(t, err, ErrDenied)
			require.False(t, ok)
		}
		previous = p.Digest()
		result, err := p.Query(db, "editions", Query{IDKey: "id"})
		require.NoError(t, err)
		require.EqualValues(t, len(expected), result.Total)
		var ids []string
		for _, row := range result.Rows {
			ids = append(ids, row["id"].(string))
		}
		require.ElementsMatch(t, expected, ids)
		candidates, err := p.Candidates(rows)
		require.NoError(t, err)
		ids = nil
		for _, r := range candidates {
			require.Len(t, r, 1)
			ids = append(ids, r["id"].Values[0])
		}
		require.ElementsMatch(t, expected, ids)
		rules = append(rules, Rule{Deny: true, When: pair("eq", key("model"), literal(Value{Type: "boolean", Values: []string{"false"}}))})
	}
}

func TestPlanSnapshotAndMasks(t *testing.T) {
	schema := Schema{
		"id":              {Type: "string", Column: "id"},
		"phone":           {Type: "string", Column: "phone"},
		"subject.allowed": {Type: "string", Many: true},
	}
	facts := Facts{"subject.allowed": set("a", "b", "a")}
	rules := []Rule{
		{Read: []string{"id", "phone"}, When: pair("contains", key("subject.allowed"), key("id"))},
		{Mask: []string{"phone"}},
		{Deny: true, Read: []string{"phone"}, When: pair("eq", key("id"), literal(text("b")))},
	}
	p, err := Compile("1", schema, facts, rules)
	require.NoError(t, err)
	same, err := Compile("1", schema, Facts{"subject.allowed": set("b", "a")}, rules)
	require.NoError(t, err)
	require.Equal(t, p.Digest(), same.Digest())
	changed, err := Compile("2", schema, facts, rules)
	require.NoError(t, err)
	_, ok, err := changed.Recheck(p.Digest(), Facts{"id": text("a")})
	require.ErrorIs(t, err, ErrDenied)
	require.False(t, ok)
	delete(schema, "id")
	delete(p.Fields(), "id")
	facts["subject.allowed"].Values[0] = "other"
	rules[0].When.Op = "unknown"
	rules[1].Mask[0] = "id"
	row, mask, ok, err := p.ProjectDetails(Facts{"id": text("a"), "phone": text("123"), "subject.allowed": set("malicious")})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"phone"}, mask)
	require.Equal(t, text("***"), row["phone"])
	row, mask, ok, err = p.ProjectDetails(Facts{"id": text("b"), "phone": text("999")})
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, mask)
	require.Equal(t, Facts{"id": text("b")}, row)
	db := database(t, "CREATE TABLE people(id TEXT, phone TEXT)")
	require.NoError(t, db.Exec("INSERT INTO people VALUES ('a','123'),('b','999')").Error)
	out, err := p.Query(db, "people", Query{IDKey: "id"})
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"id": "a", "phone": "***"}, {"id": "b"}}, out.Rows)
}

func TestTypedSelectors(t *testing.T) {
	db := database(t, "CREATE TABLE typed(id INTEGER PRIMARY KEY, amount REAL, active BOOLEAN, since TEXT, flags TEXT)")
	require.NoError(t, db.Exec(`INSERT INTO typed VALUES (11,1.25,1,'2026-01-31T09:00:00Z','[true,false,true]')`).Error)
	fields := Schema{
		"id":     {Type: "integer", Column: "id"},
		"amount": {Type: "number", Column: "amount"},
		"since":  {Type: "timestamp", Column: "since"},
		"active": {Type: "boolean", Column: "active"},
		"flags":  {Type: "boolean", Column: "flags", Many: true},
	}
	val := func(kind, v string) Value { return Value{Type: kind, Values: []string{v}} }
	facts := Facts{"id": val("integer", "11"), "amount": val("number", "1.25"), "since": val("timestamp", "2026-01-31T09:00:00Z"), "active": val("boolean", "true"), "flags": {Type: "boolean", Many: true, Values: []string{"true", "false"}}}
	when := group("and",
		pair("gte", key("id"), literal(val("integer", "10"))),
		pair("lt", key("amount"), literal(val("number", "2.0"))),
		pair("lte", literal(val("timestamp", "2026-01-01T00:00:00Z")), key("since")),
		pair("contains", key("flags"), key("active")),
		pair("ne", key("active"), literal(val("boolean", "false"))))
	p := compile(t, fields, nil, []Rule{{When: when, Read: []string{"id", "amount", "since", "active", "flags"}, Filter: []string{"amount", "active"}}})
	_, ok, err := p.Project(facts)
	require.NoError(t, err)
	require.True(t, ok)
	q := Query{IDKey: "id", IDs: []string{"11"}, Filters: []Filter{{Key: "amount", Op: "gt", Value: val("number", "1")}, {Key: "active", Op: "eq", Value: val("boolean", "true")}}}
	result, err := p.Query(db, "typed", q)
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"id": int64(11), "amount": 1.25, "active": true, "since": "2026-01-31T09:00:00Z", "flags": []any{false, true}}}, result.Rows)
	q.Filters[0].Value = text("1")
	_, err = p.Query(db, "typed", q)
	require.ErrorIs(t, err, ErrInvalid)
	_, err = p.Query(nil, "typed", q)
	require.ErrorIs(t, err, ErrUnsupported)
	for _, bad := range []Value{val("number", "NaN"), val("number", "Inf"), val("boolean", "1"), val("integer", "01"), val("timestamp", "2025-02-29T00:00:00Z"), val("string", "a\x00b")} {
		_, err = Normalize(bad)
		require.ErrorIs(t, err, ErrInvalid)
	}
}
