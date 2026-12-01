// Package migrations содержит SQL-миграции, встроенные в бинарник.
package migrations

import "embed"

// FS — встроенные SQL-файлы. Файлы применяются в лексикографическом порядке
// имён и фиксируются в таблице schema_migrations.
//
//go:embed *.sql
var FS embed.FS
