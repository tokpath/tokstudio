package db

import (
	"context"
	"fmt"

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
