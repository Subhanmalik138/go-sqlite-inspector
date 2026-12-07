// Command sqlite-inspect is a read-only inspector for SQLite database files.
//
// It parses the file format directly — no SQL engine, no dependencies — and
// reports on the header, the schema, table contents and structural health:
//
//	sqlite-inspect info   <db>             database header and statistics
//	sqlite-inspect tables <db>             tables with row counts
//	sqlite-inspect schema <db> [--table T] CREATE statements
//	sqlite-inspect dump   <db> <table>     every row of a table
//	sqlite-inspect check  <db>             structural integrity check
//
// Every command accepts --json for machine-readable output. check exits 2
// when it finds problems, 0 when the file looks healthy; other failures
// exit 1.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Subhanmalik138/go-sqlite-inspector/internal/sqlite"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 1
	}
	switch args[0] {
	case "info":
		return cmdInfo(args[1:])
	case "tables":
		return cmdTables(args[1:])
	case "schema":
		return cmdSchema(args[1:])
	case "dump":
		return cmdDump(args[1:])
	case "check":
		return cmdCheck(args[1:])
	case "-h", "--help", "help":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", args[0])
		usage(os.Stderr)
		return 1
	}
}

func usage(w *os.File) {
	fmt.Fprint(w, `sqlite-inspect — read-only SQLite database file inspector

Usage:
  sqlite-inspect info   <db>             database header and statistics
  sqlite-inspect tables <db>             tables with row counts
  sqlite-inspect schema <db> [--table T] CREATE statements
  sqlite-inspect dump   <db> <table>     every row of a table
  sqlite-inspect check  <db>             structural integrity check

Flags (every command):
  --json    machine-readable JSON output

Exit codes: 0 ok, 1 usage or operational error, 2 check found problems.
`)
}

func openDB(path string) (*sqlite.Database, error) {
	return sqlite.Open(path)
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// jsonValue converts a sqlite.Value to something encoding/json can render.
// Blobs become base64 strings so the output stays valid JSON.
func jsonValue(v sqlite.Value) any {
	switch v.Kind {
	case sqlite.KindNull:
		return nil
	case sqlite.KindInt:
		return v.Int
	case sqlite.KindFloat:
		return v.Float
	case sqlite.KindText:
		return v.Text
	case sqlite.KindBlob:
		return map[string]string{
			"blob_base64": base64.StdEncoding.EncodeToString(v.Blob),
			"bytes":       fmt.Sprintf("%d", len(v.Blob)),
		}
	default:
		return nil
	}
}

func cmdInfo(args []string) int {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sqlite-inspect info <db> [--json]")
		return 1
	}
	db, err := openDB(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	h := db.Header
	if *asJSON {
		printJSON(map[string]any{
			"path":                db.Path,
			"page_size":           h.PageSize,
			"write_version":       h.WriteVersion,
			"read_version":        h.ReadVersion,
			"reserved_space":      h.ReservedSpace,
			"change_counter":      h.ChangeCounter,
			"database_size_pages": h.DatabaseSizePages,
			"file_pages":          db.PageCount(),
			"freelist_trunk_page": h.FreelistTrunkPage,
			"freelist_pages":      h.FreelistPages,
			"schema_cookie":       h.SchemaCookie,
			"schema_format":       h.SchemaFormat,
			"text_encoding":       h.EncodingName(),
			"user_version":        h.UserVersion,
			"application_id":      h.ApplicationID,
			"sqlite_version":      h.SQLiteVersion,
			"version_valid_for":   h.VersionValidFor,
			"incremental_vacuum":  h.IncrementalVacuum,
			"largest_root_page":   h.LargestRootPage,
			"default_cache_size":  h.DefaultCacheSize,
		})
		return 0
	}
	fmt.Printf("Database: %s\n", db.Path)
	fmt.Printf("Page size:            %d bytes\n", h.PageSize)
	fmt.Printf("File pages:           %d (header says %d)\n", db.PageCount(), h.DatabaseSizePages)
	fmt.Printf("Write/read version:   %d / %d\n", h.WriteVersion, h.ReadVersion)
	fmt.Printf("Reserved per page:    %d bytes\n", h.ReservedSpace)
	fmt.Printf("Change counter:       %d\n", h.ChangeCounter)
	fmt.Printf("Schema cookie:        %d (format %d)\n", h.SchemaCookie, h.SchemaFormat)
	fmt.Printf("Text encoding:        %s\n", h.EncodingName())
	fmt.Printf("Freelist:             %d pages, trunk page %d\n", h.FreelistPages, h.FreelistTrunkPage)
	fmt.Printf("User version:         %d\n", h.UserVersion)
	fmt.Printf("Application ID:       %d\n", h.ApplicationID)
	fmt.Printf("Incremental vacuum:   %d\n", h.IncrementalVacuum)
	fmt.Printf("Largest root page:    %d\n", h.LargestRootPage)
	fmt.Printf("Default cache size:   %d\n", h.DefaultCacheSize)
	fmt.Printf("Version valid for:    %d\n", h.VersionValidFor)
	fmt.Printf("SQLite version:       %d\n", h.SQLiteVersion)
	return 0
}

func cmdTables(args []string) int {
	fs := flag.NewFlagSet("tables", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sqlite-inspect tables <db> [--json]")
		return 1
	}
	db, err := openDB(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	tables, err := db.Tables()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *asJSON {
		printJSON(tables)
		return 0
	}
	if len(tables) == 0 {
		fmt.Println("No tables.")
		return 0
	}
	fmt.Printf("%-28s %8s  %s\n", "TABLE", "ROWS", "ROOT")
	for _, t := range tables {
		fmt.Printf("%-28s %8d  %d\n", t.Name, t.RowCount, t.RootPage)
	}
	return 0
}

func cmdSchema(args []string) int {
	fs := flag.NewFlagSet("schema", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "JSON output")
	table := fs.String("table", "", "show only this table")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sqlite-inspect schema <db> [--table NAME] [--json]")
		return 1
	}
	db, err := openDB(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	schema, err := db.Schema()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	var entries []sqlite.SchemaEntry
	for _, e := range schema {
		if *table != "" && e.Name != *table {
			continue
		}
		entries = append(entries, e)
	}
	if *table != "" && len(entries) == 0 {
		fmt.Fprintf(os.Stderr, "error: no such object: %s\n", *table)
		return 1
	}
	if *asJSON {
		printJSON(entries)
		return 0
	}
	for _, e := range entries {
		fmt.Printf("-- %s %q (root page %d)\n%s;\n\n", e.Type, e.Name, e.RootPage, e.SQL)
	}
	return 0
}

func cmdDump(args []string) int {
	fs := flag.NewFlagSet("dump", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "JSON output")
	limit := fs.Int("limit", 0, "dump at most N rows (0 = all)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: sqlite-inspect dump <db> <table> [--json] [--limit N]")
		return 1
	}
	db, err := openDB(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	columns, rows, err := db.Dump(fs.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *limit > 0 && len(rows) > *limit {
		rows = rows[:*limit]
	}
	if *asJSON {
		out := make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			obj := map[string]any{"rowid": r.RowID}
			for i, v := range r.Values {
				name := fmt.Sprintf("column%d", i+1)
				if i < len(columns) {
					name = columns[i]
				}
				obj[name] = jsonValue(v)
			}
			out = append(out, obj)
		}
		printJSON(out)
		return 0
	}
	fmt.Printf("-- %s: %d row(s)\n", fs.Arg(1), len(rows))
	header := append([]string{"rowid"}, columns...)
	fmt.Println(strings.Join(header, " | "))
	for _, r := range rows {
		cells := []string{fmt.Sprintf("%d", r.RowID)}
		for _, v := range r.Values {
			cells = append(cells, v.String())
		}
		fmt.Println(strings.Join(cells, " | "))
	}
	return 0
}

func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sqlite-inspect check <db> [--json]")
		return 1
	}
	db, err := openDB(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	issues := db.Check()
	if *asJSON {
		printJSON(map[string]any{"path": db.Path, "ok": len(issues) == 0, "issues": issues})
	} else if len(issues) == 0 {
		fmt.Printf("%s: OK — %d pages, no issues found.\n", db.Path, db.PageCount())
	} else {
		for _, iss := range issues {
			fmt.Printf("[%s] %s\n", iss.Severity, iss.Message)
		}
		fmt.Printf("%s: %d issue(s) found.\n", db.Path, len(issues))
	}
	if len(issues) > 0 {
		return 2
	}
	return 0
}
