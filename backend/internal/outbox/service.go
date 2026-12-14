// Package outbox exposes the immutable migration chain of the unused queue.
// The portal transition checks for outstanding records before retiring it.
package outbox

import (
	"embed"
	"io/fs"
)

//go:embed migrate/*.sql
var migrationFS embed.FS

func Migrations() (string, fs.FS) {
	sub, err := fs.Sub(migrationFS, "migrate")
	if err != nil {
		panic(err)
	}
	return "outbox", sub
}
