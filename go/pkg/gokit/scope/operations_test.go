package scope_test

import (
	"testing"

	. "github.com/ncraft-io/ncraft/go/pkg/gokit/scope"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestScopedOperations(t *testing.T) {
	db := database(t, `CREATE TABLE work(id TEXT PRIMARY KEY, revision INTEGER, company TEXT, phone TEXT, amount INTEGER, active INTEGER, secret TEXT);
    INSERT INTO work VALUES('1',1,'A','010',9,1,'never'),('2',1,'B','020',11,1,'never');`)
	fields := Schema{}
	for key, kind := range map[string]string{"id": "string", "revision": "integer", "company": "string", "phone": "string", "amount": "integer", "active": "boolean", "secret": "string"} {
		fields[key] = Field{Column: key, Type: kind}
	}
	rule := Rule{When: pair("eq", key("company"), literal(text("A"))), Read: []string{"id", "revision", "amount", "company"}, Mask: []string{"phone"},
		Create: []string{"amount", "active"}, Update: []string{"phone", "amount", "active", "company"}, Export: []string{"phone", "id", "secret"}, Aggregate: []string{"amount", "phone", "company"}, Filter: []string{"company"}, Sort: []string{"amount"}}
	plan := compile(t, fields, nil, []Rule{rule})
	exported, err := plan.Query(db, "work", Query{IDKey: "id", Export: true})
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"id": "1", "phone": "***"}}, exported.Rows)
	narrowed, err := plan.Query(db, "work", Query{IDKey: "id", Export: true, Filters: []Filter{{Key: "company", Op: "eq", Value: text("A")}}, Order: []Order{{Key: "amount"}}})
	require.NoError(t, err)
	require.Equal(t, exported, narrowed)
	_, err = plan.Query(db, "work", Query{IDKey: "id", Export: true, Order: []Order{{Key: "company"}}})
	require.ErrorIs(t, err, ErrDenied)
	_, err = plan.Query(db, "work", Query{IDKey: "id", Export: true, Fields: []string{"amount"}})
	require.ErrorIs(t, err, ErrDenied)
	stats := func(key string) ([]map[string]any, error) {
		return plan.Aggregate(db, "work", Query{IDKey: "id"}, Aggregate{Key: key, Functions: []string{"count", "sum"}, Groups: []string{"company"}})
	}
	total, err := stats("amount")
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"company": "A", "count": int64(1), "sum": int64(9)}}, total)
	_, err = plan.Aggregate(db, "work", Query{IDKey: "id"}, Aggregate{Key: "phone", Functions: []string{"count"}})
	require.ErrorIs(t, err, ErrDenied)
	zero, err := ScalarValue("integer", int64(0))
	require.NoError(t, err)
	off, err := ScalarValue("boolean", false)
	require.NoError(t, err)
	update := Mutation{ID: "1", Revision: 1, Patch: map[string]*Value{"amount": &zero, "active": &off, "phone": nil}}
	save := func(changes ...Mutation) error {
		return db.Transaction(func(tx *gorm.DB) error {
			for _, change := range changes {
				if err := plan.Mutate(tx, "work", change, func(Facts, Facts) error { return nil }); err != nil {
					return err
				}
			}
			return nil
		})
	}
	other := update
	other.ID = "2"
	require.ErrorIs(t, save(update, other), ErrDenied)
	total, err = stats("amount")
	require.NoError(t, err)
	require.Equal(t, int64(9), total[0]["sum"])
	require.NoError(t, save(update))
	require.ErrorIs(t, save(update), ErrConflict)
	var count int64
	require.NoError(t, db.Raw("SELECT count(*) FROM work WHERE id='1' AND active=0 AND amount=0 AND phone IS NULL AND secret='never' AND revision=2").Scan(&count).Error)
	require.Equal(t, int64(1), count)
	b := text("B")
	require.ErrorIs(t, save(Mutation{ID: "1", Revision: 2, Patch: map[string]*Value{"company": &b}}), ErrDenied)
	require.NoError(t, save(Mutation{ID: "3", Create: true, Initial: Facts{"company": text("A")}, Patch: map[string]*Value{"amount": &zero, "active": &off}}))
}
