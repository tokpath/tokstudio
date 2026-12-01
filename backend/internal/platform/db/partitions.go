package db

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// EnsureMonthlyPartitions precreates partitions surrounding the current UTC
// month. Startup and the durable maintenance worker may call it concurrently.
func EnsureMonthlyPartitions(ctx context.Context, gdb *gorm.DB) error {
	if err := gdb.WithContext(ctx).Exec("SELECT tokenhub_ensure_monthly_partitions()").Error; err != nil {
		return fmt.Errorf("ensure monthly partitions: %w", err)
	}
	return nil
}

// EnsureHistoricalMonth handles facts old enough to fall outside the months
// prepared at startup. Standalone domain schemas still use ordinary tables.
func EnsureHistoricalMonth(tx *gorm.DB, at time.Time, family string) error {
	now := time.Now().UTC()
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if !at.Before(thisMonth.AddDate(0, -1, 0)) {
		return nil
	}
	var partitioned bool
	err := tx.Raw("SELECT to_regprocedure('tokenhub_ensure_historical_month(timestamptz,text)') IS NOT NULL").Scan(&partitioned).Error
	if err != nil || !partitioned {
		return err
	}
	return tx.Exec("SELECT tokenhub_ensure_historical_month(?, ?)", at, family).Error
}
