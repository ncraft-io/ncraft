package credential

import (
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Quota is a shared fixed-window counter. Only a digest of the server's
// namespace and selector is retained, never a caller-supplied bearer value.
type Quota struct {
	ID          string `gorm:"primaryKey;size:64"`
	WindowStart int64
	Used        int
}

func (Quota) TableName() string { return "ncraft_credential_quota" }

// TakeQuota must be called inside a transaction. Conditional writes arbitrate
// between instances. The caller may commit usage even when a later check fails.
func TakeQuota(tx *gorm.DB, key string, limit int, now time.Time, window time.Duration) (int, error) {
	if tx == nil || key == "" || limit <= 0 || window < time.Second || now.IsZero() {
		return 0, unavailable()
	}
	r := Quota{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d:%s", window, key)))), WindowStart: now.Truncate(window).UnixNano()}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&r).Error; err != nil {
		return 0, unavailable()
	}
	if err := tx.Model(&r).Where("window_start < ?", r.WindowStart).UpdateColumns(map[string]any{"window_start": r.WindowStart, "used": 0}).Error; err != nil {
		return 0, unavailable()
	}
	n := tx.Model(&r).Where("window_start = ? AND used < ?", r.WindowStart, limit).UpdateColumn("used", gorm.Expr("used + 1"))
	if n.Error != nil {
		return 0, unavailable()
	}
	if n.RowsAffected != 1 {
		return limit, core.NewResourceExhaustedError("rate limited")
	}
	if err := tx.First(&r, "id = ?", r.ID).Error; err != nil {
		return 0, unavailable()
	}
	return r.Used, nil
}
