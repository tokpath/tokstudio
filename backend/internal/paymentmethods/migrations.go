// Package paymentmethods preserves the immutable schema history for in-place upgrades.
package paymentmethods

import (
	"embed"
	"io/fs"
)

//go:embed migrate/*.sql
var migrationFS embed.FS

func Migrations() (string, fs.FS) {
	f, err := fs.Sub(migrationFS, "migrate")
	if err != nil {
		panic(err)
	}
	return "paymentmethods", f
}
