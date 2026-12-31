// Package migrations embeds the SQL migrations. Each schema has its own set,
// owned by the service that owns the schema, with its own goose version
// table, so a set can evolve (and roll back) independently. Stage-specific
// tables go into the set of their owner.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed commerce/*.sql webhooks/*.sql
var files embed.FS

type Set struct {
	Name string // schema name and suffix of the goose version table
	FS   fs.FS
}

// Sets are applied in this order; webhooks references commerce.merchants.
func Sets() []Set {
	return []Set{sub("commerce"), sub("webhooks")}
}

func sub(name string) Set {
	fsys, err := fs.Sub(files, name)
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return Set{Name: name, FS: fsys}
}
