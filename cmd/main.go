// Package main – cmd/main.go
// Thin entry-point binary for the English-SQL compiler/runner.
// Delegates everything to the esql library package (src/).
package main

import (
	"os"

	esql "english-sql/src"
)

func main() {
	os.Exit(esql.Main(os.Args[1:]))
}
