package scope_test

import (
	"slices"
	"testing"

	. "github.com/ncraft-io/ncraft/go/pkg/gokit/scope"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestVersionedDelete(t *testing.T) {
	db := database(t, `CREATE TABLE work(id TEXT PRIMARY KEY COLLATE NOCASE, revision INTEGER, company TEXT);
    INSERT INTO work VALUES('a',1,'A'),('b',2,'A'),('c',1,'B');`)
	fields := Schema{"id": {Column: "id", Type: "string"}, "revision": {Column: "revision", Type: "integer"}, "company": {Column: "company", Type: "string"}}
	read := Rule{Read: []string{"id", "revision"}, Update: []string{"company"}}
	grant := Rule{Delete: true, When: pair("eq", key("company"), literal(text("A")))}
	plan := compile(t, fields, nil, []Rule{read, grant})
	first, second := DeleteTarget{"a", 1}, DeleteTarget{"b", 2}
	guard := func(Facts) error { return nil }
	remove := func(p *Plan, targets ...DeleteTarget) error {
		return db.Transaction(func(tx *gorm.DB) error { return p.DeleteBatch(tx, "work", targets, guard) })
	}
	require.ErrorIs(t, plan.DeleteBatch(db, "work", []DeleteTarget{first}, guard), ErrUnsupported)
	require.ErrorIs(t, remove(compile(t, fields, nil, []Rule{read}), first), ErrDenied)
	denied := compile(t, fields, nil, []Rule{read, grant, {Deny: true, Delete: true}})
	require.NotEqual(t, plan.Digest(), denied.Digest())
	_, visible, err := denied.Project(Facts{"company": text("A"), "id": text("a")})
	require.NoError(t, err)
	require.True(t, visible)
	require.ErrorIs(t, remove(denied, first), ErrDenied)
	for _, block := range []Rule{{Deny: true}, {Hide: []string{"revision"}}, {Mask: []string{"id"}}} {
		require.ErrorIs(t, remove(compile(t, fields, nil, []Rule{read, grant, block}), first), ErrDenied)
	}
	for _, batch := range [][]DeleteTarget{nil, {first, first}, {{"", 1}}, {{"a", 0}}, {{"a", -1}}, make([]DeleteTarget, MaxDeleteBatch+1)} {
		require.ErrorIs(t, remove(plan, batch...), ErrInvalid)
	}
	require.ErrorIs(t, remove(plan, DeleteTarget{"A", 1}), ErrDenied)
	require.ErrorIs(t, remove(plan, first, DeleteTarget{"c", 1}), ErrDenied)
	require.ErrorIs(t, remove(plan, first, DeleteTarget{"b", 1}), ErrConflict)
	require.ErrorIs(t, db.Transaction(func(tx *gorm.DB) error {
		return plan.DeleteBatch(tx, "work", []DeleteTarget{first, second}, func(row Facts) error {
			if slices.Equal(row["id"].Values, []string{"b"}) {
				return ErrDenied
			}
			return nil
		})
	}), ErrDenied)
	require.NoError(t, db.Exec("CREATE TEMP TRIGGER indirect AFTER DELETE ON main.work BEGIN DELETE FROM work; END").Error)
	require.ErrorIs(t, remove(plan, first), ErrUnsupported)
	require.NoError(t, db.Exec("DROP TRIGGER indirect").Error)
	require.NoError(t, db.Exec("CREATE TABLE linked(parent TEXT REFERENCES WORK(id) ON DELETE CASCADE)").Error)
	require.ErrorIs(t, remove(plan, first), ErrUnsupported)
	require.NoError(t, db.Exec("DROP TABLE linked").Error)
	batch := []DeleteTarget{second, first}
	require.NoError(t, remove(plan, batch...))
	require.Equal(t, second, batch[0])
	var ids []string
	require.NoError(t, db.Table("work").Pluck("id", &ids).Error)
	require.Equal(t, []string{"c"}, ids)
}
