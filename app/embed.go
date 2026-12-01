package appassets

import "embed"

//go:embed sql/*.sql
var SQLFS embed.FS

//go:embed static static/logos
var StaticFS embed.FS
