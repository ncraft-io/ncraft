package credential_test

import (
	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"github.com/ncraft-io/ncraft/go/pkg/gokit/credential"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedQuota(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "quota.db") + "?_busy_timeout=5000"
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(dsn))
		if err != nil {
			t.Fatal(err)
		}
		underlying, _ := db.DB()
		t.Cleanup(func() { underlying.Close() })
		return db
	}
	db := []*gorm.DB{open(), open()}
	if err := db[0].AutoMigrate(&credential.Quota{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	take := func(i int, key string, when time.Time) error {
		return db[i%2].Transaction(func(tx *gorm.DB) error { _, err := credential.TakeQuota(tx, key, 4, when, time.Minute); return err })
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := take(i, "person/1", now); err == nil {
				accepted.Add(1)
			} else if !core.IsResourceExhaustedError(err) || credential.Reason(err) != "rate_limited" {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 4 || take(1, "person/2", now) != nil || take(0, "person/1", now.Add(time.Minute)) != nil || take(0, "person/1", now) == nil {
		t.Fatal("quota was reset, shared across keys, or exceeded", accepted.Load())
	}
}
