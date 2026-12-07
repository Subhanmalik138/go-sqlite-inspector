package sqlite

import (
	"encoding/binary"
	"fmt"
	"os"
	"strings"
)

// Database is an opened SQLite file, held in memory. The inspector never
// writes to the file; Open only reads it.
type Database struct {
	Path       string
	Header     *Header
	data       []byte
	pageSize   int
	usableSize int
}

// Open reads a SQLite file and parses its header.
func Open(path string) (*Database, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 100 {
		return nil, fmt.Errorf("%s: file too small to be a SQLite database (%d bytes)", path, len(data))
	}
	hdr, err := ParseHeader(data[:100])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if hdr.PageSize <= 0 || hdr.PageSize&(hdr.PageSize-1) != 0 {
		return nil, fmt.Errorf("%s: invalid page size %d", path, hdr.PageSize)
	}
	db := &Database{
		Path:       path,
		Header:     hdr,
		data:       data,
		pageSize:   hdr.PageSize,
		usableSize: hdr.PageSize - int(hdr.ReservedSpace),
	}
	return db, nil
}

// PageCount returns the number of pages in the file, from its actual size.
func (db *Database) PageCount() int {
	return len(db.data) / db.pageSize
}

// page returns the raw bytes of 1-based page number n.
func (db *Database) page(n uint32) ([]byte, error) {
	if n == 0 {
		return nil, fmt.Errorf("page 0 does not exist")
	}
	start := int(n-1) * db.pageSize
	if start < 0 || start+db.pageSize > len(db.data) {
		return nil, fmt.Errorf("page %d out of range (file holds %d pages)", n, db.PageCount())
	}
	return db.data[start : start+db.pageSize], nil
}

// ---------------------------------------------------------------------------
// Schema
// ---------------------------------------------------------------------------

// SchemaEntry is one row of the sqlite_schema table (page 1).
type SchemaEntry struct {
	Type     string `json:"type"`      // table, index, view, trigger
	Name     string `json:"name"`      // object name
	Table    string `json:"table"`     // table the object belongs to
	RootPage uint32 `json:"root_page"` // 0 for views and virtual tables
	SQL      string `json:"sql"`       // CREATE statement
}

// Schema returns every row of sqlite_schema in rowid order.
func (db *Database) Schema() ([]SchemaEntry, error) {
	var entries []SchemaEntry
	err := db.walkTableBTree(1, func(rowid int64, values []Value) error {
		if len(values) != 5 {
			return fmt.Errorf("sqlite_schema row %d has %d columns, want 5", rowid, len(values))
		}
		str := func(v Value) string {
			if v.Kind == KindText {
				return v.Text
			}
			return ""
		}
		var root uint32
		if values[3].Kind == KindInt {
			root = uint32(values[3].Int)
		}
		entries = append(entries, SchemaEntry{
			Type:     str(values[0]),
			Name:     str(values[1]),
			Table:    str(values[2]),
			RootPage: root,
			SQL:      str(values[4]),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// TableInfo describes one table: its schema entry plus its row count.
type TableInfo struct {
	SchemaEntry
	RowCount int      `json:"row_count"`
	Columns  []string `json:"columns"`
}

// Tables returns every table in the database (including sqlite_sequence and
// other internal tables) with row counts and column names.
func (db *Database) Tables() ([]TableInfo, error) {
	schema, err := db.Schema()
	if err != nil {
		return nil, err
	}
	var tables []TableInfo
	for _, e := range schema {
		if e.Type != "table" || e.RootPage == 0 {
			continue
		}
		count, err := db.countRows(e.RootPage)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", e.Name, err)
		}
		tables = append(tables, TableInfo{
			SchemaEntry: e,
			RowCount:    count,
			Columns:     columnNames(e.SQL),
		})
	}
	return tables, nil
}

// Row is one row of a table: its rowid and decoded column values.
type Row struct {
	RowID  int64   `json:"rowid"`
	Values []Value `json:"values"`
}

// Dump returns every row of the named table, plus its column names.
func (db *Database) Dump(table string) ([]string, []Row, error) {
	schema, err := db.Schema()
	if err != nil {
		return nil, nil, err
	}
	var entry *SchemaEntry
	for i := range schema {
		if schema[i].Type == "table" && schema[i].Name == table {
			entry = &schema[i]
			break
		}
	}
	if entry == nil {
		return nil, nil, fmt.Errorf("no such table: %s", table)
	}
	if entry.RootPage == 0 {
		return nil, nil, fmt.Errorf("table %s has no storage (virtual table or view)", table)
	}
	var rows []Row
	err = db.walkTableBTree(entry.RootPage, func(rowid int64, values []Value) error {
		rows = append(rows, Row{RowID: rowid, Values: values})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return columnNames(entry.SQL), rows, nil
}

// countRows counts the rows stored in the table b-tree rooted at root.
func (db *Database) countRows(root uint32) (int, error) {
	count := 0
	err := db.walkTableBTree(root, func(rowid int64, values []Value) error {
		count++
		return nil
	})
	return count, err
}

// walkTableBTree visits every row of the table b-tree rooted at root, in
// rowid order, calling fn for each row.
func (db *Database) walkTableBTree(root uint32, fn func(rowid int64, values []Value) error) error {
	return db.walkTablePage(root, 1, fn)
}

func (db *Database) walkTablePage(pageNo uint32, depth int, fn func(rowid int64, values []Value) error) error {
	if depth > 100 {
		return fmt.Errorf("b-tree deeper than 100 levels at page %d: corrupt file?", pageNo)
	}
	page, err := db.page(pageNo)
	if err != nil {
		return err
	}
	off := 0
	if pageNo == 1 {
		off = 100 // the database header occupies the first 100 bytes
	}
	hdr, err := parsePageHeader(page, off)
	if err != nil {
		return fmt.Errorf("page %d: %w", pageNo, err)
	}
	if !hdr.isTable() {
		return fmt.Errorf("page %d: expected a table b-tree page, got type 0x%02x", pageNo, hdr.typ)
	}
	ptrs, err := cellPointers(page, hdr, off)
	if err != nil {
		return fmt.Errorf("page %d: %w", pageNo, err)
	}
	switch hdr.typ {
	case pageLeafTable:
		for _, ptr := range ptrs {
			rowid, payload, err := db.parseTableLeafCell(page, int(ptr))
			if err != nil {
				return fmt.Errorf("page %d cell at %d: %w", pageNo, ptr, err)
			}
			values, err := decodeRecord(payload, db.Header.Encoding)
			if err != nil {
				return fmt.Errorf("page %d row %d: %w", pageNo, rowid, err)
			}
			if err := fn(rowid, values); err != nil {
				return err
			}
		}
	case pageInteriorTable:
		for _, ptr := range ptrs {
			child, _, err := parseTableInteriorCell(page, int(ptr))
			if err != nil {
				return fmt.Errorf("page %d cell at %d: %w", pageNo, ptr, err)
			}
			if err := db.walkTablePage(child, depth+1, fn); err != nil {
				return err
			}
		}
		if err := db.walkTablePage(hdr.rightmost, depth+1, fn); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Integrity check
// ---------------------------------------------------------------------------

// Issue is one problem found by Check.
type Issue struct {
	Severity string `json:"severity"` // error or warning
	Message  string `json:"message"`
}

// Check validates the file structure: header fields, file size, the freelist
// chain, and a full walk of every table and index b-tree. It returns the
// list of issues found; an empty list means the file looks healthy.
func (db *Database) Check() []Issue {
	var issues []Issue
	add := func(sev, format string, args ...any) {
		issues = append(issues, Issue{Severity: sev, Message: fmt.Sprintf(format, args...)})
	}

	if db.Header.PageSize < 512 || db.Header.PageSize > 65536 {
		add("error", "page size %d is outside the valid range 512-65536", db.Header.PageSize)
	}
	if db.Header.MaxPayloadFraction != 64 || db.Header.MinPayloadFraction != 32 || db.Header.LeafPayloadFraction != 32 {
		add("error", "payload fractions must be 64/32/32, got %d/%d/%d",
			db.Header.MaxPayloadFraction, db.Header.MinPayloadFraction, db.Header.LeafPayloadFraction)
	}
	if db.Header.SchemaFormat < 1 || db.Header.SchemaFormat > 4 {
		add("error", "schema format %d is outside the valid range 1-4", db.Header.SchemaFormat)
	}
	if db.Header.Encoding < 1 || db.Header.Encoding > 3 {
		add("error", "text encoding %d is not 1 (UTF-8), 2 (UTF-16le) or 3 (UTF-16be)", db.Header.Encoding)
	}
	if len(db.data)%db.pageSize != 0 {
		add("warning", "file size %d is not a whole number of %d-byte pages", len(db.data), db.pageSize)
	}
	if int(db.Header.DatabaseSizePages) != db.PageCount() {
		add("warning", "header says the database is %d pages but the file holds %d", db.Header.DatabaseSizePages, db.PageCount())
	}

	// Freelist chain.
	if err := db.checkFreelist(); err != nil {
		add("error", "freelist: %v", err)
	}

	// Schema + every b-tree.
	schema, err := db.Schema()
	if err != nil {
		add("error", "cannot read sqlite_schema: %v", err)
		return issues
	}
	for _, e := range schema {
		if e.RootPage == 0 {
			continue
		}
		switch e.Type {
		case "table":
			if err := db.walkTableBTree(e.RootPage, func(int64, []Value) error { return nil }); err != nil {
				add("error", "table %s: %v", e.Name, err)
			}
		case "index":
			if err := db.walkIndexBTree(e.RootPage, 1); err != nil {
				add("error", "index %s: %v", e.Name, err)
			}
		}
	}
	return issues
}

// checkFreelist walks the freelist trunk chain and verifies the leaf count
// matches the header.
func (db *Database) checkFreelist() error {
	trunk := db.Header.FreelistTrunkPage
	leaves := uint32(0)
	seen := map[uint32]bool{}
	for trunk != 0 {
		if seen[trunk] {
			return fmt.Errorf("freelist trunk chain loops at page %d", trunk)
		}
		seen[trunk] = true
		page, err := db.page(trunk)
		if err != nil {
			return err
		}
		if len(page) < 8 {
			return fmt.Errorf("trunk page %d too small", trunk)
		}
		next := binary.BigEndian.Uint32(page[0:4])
		count := binary.BigEndian.Uint32(page[4:8])
		leaves += count
		if int(8+count*4) > len(page) {
			return fmt.Errorf("trunk page %d claims %d leaf pages but the page is too small", trunk, count)
		}
		trunk = next
	}
	if leaves != db.Header.FreelistPages {
		return fmt.Errorf("freelist holds %d leaf pages but the header says %d", leaves, db.Header.FreelistPages)
	}
	return nil
}

// walkIndexBTree validates the structure of an index b-tree without decoding
// its records: page types, cell counts, child pointers and the rightmost
// pointer must all resolve.
func (db *Database) walkIndexBTree(pageNo uint32, depth int) error {
	if depth > 100 {
		return fmt.Errorf("b-tree deeper than 100 levels at page %d: corrupt file?", pageNo)
	}
	page, err := db.page(pageNo)
	if err != nil {
		return err
	}
	off := 0
	if pageNo == 1 {
		off = 100
	}
	hdr, err := parsePageHeader(page, off)
	if err != nil {
		return fmt.Errorf("page %d: %w", pageNo, err)
	}
	if hdr.isTable() {
		return fmt.Errorf("page %d: expected an index b-tree page, got table page type 0x%02x", pageNo, hdr.typ)
	}
	ptrs, err := cellPointers(page, hdr, off)
	if err != nil {
		return fmt.Errorf("page %d: %w", pageNo, err)
	}
	if hdr.typ == pageInteriorIndex {
		for _, ptr := range ptrs {
			child, err := db.parseIndexInteriorCell(page, int(ptr))
			if err != nil {
				return fmt.Errorf("page %d cell at %d: %w", pageNo, ptr, err)
			}
			if err := db.walkIndexBTree(child, depth+1); err != nil {
				return err
			}
		}
		if err := db.walkIndexBTree(hdr.rightmost, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// CREATE TABLE parsing
// ---------------------------------------------------------------------------

// columnNames extracts column names from a CREATE TABLE statement. It is a
// small purpose-built parser, not a SQL parser: it finds the top-level
// comma-separated list inside the outer parentheses and takes the first
// identifier of each item, skipping table constraints.
func columnNames(sql string) []string {
	open := strings.Index(sql, "(")
	close := strings.LastIndex(sql, ")")
	if open < 0 || close <= open {
		return nil
	}
	inner := sql[open+1 : close]
	var cols []string
	depth := 0
	start := 0
	// Track quoted regions so commas inside string literals and quoted
	// identifiers (e.g. DEFAULT 'a,b') do not split columns.
	var quote byte // 0 = unquoted, otherwise the closing quote byte
	flush := func(end int) {
		item := strings.TrimSpace(inner[start:end])
		if name := firstIdentifier(item); name != "" {
			cols = append(cols, name)
		}
	}
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if quote != 0 {
			if c == quote {
				// Doubled quotes ('', "") are an escaped quote, not the end.
				if i+1 < len(inner) && inner[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '[':
			quote = ']'
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				flush(i)
				start = i + 1
			}
		}
	}
	flush(len(inner))
	return cols
}

// firstIdentifier returns the first identifier of a column definition, or ""
// when the item is a table constraint (PRIMARY KEY, FOREIGN KEY, UNIQUE,
// CHECK, CONSTRAINT, LIKE).
func firstIdentifier(item string) string {
	item = strings.TrimSpace(item)
	if item == "" {
		return ""
	}
	upper := strings.ToUpper(item)
	for _, kw := range []string{"PRIMARY KEY", "FOREIGN KEY", "UNIQUE", "CHECK", "CONSTRAINT", "LIKE"} {
		if strings.HasPrefix(upper, kw) {
			return ""
		}
	}
	// Quoted identifier: "name", `name`, [name].
	if len(item) > 0 && (item[0] == '"' || item[0] == '`' || item[0] == '[') {
		closer := byte('"')
		if item[0] == '`' {
			closer = '`'
		} else if item[0] == '[' {
			closer = ']'
		}
		end := strings.IndexByte(item[1:], closer)
		if end >= 0 {
			return item[1 : 1+end]
		}
		return ""
	}
	// Bare identifier: up to the first space or parenthesis.
	for i := 0; i < len(item); i++ {
		if item[i] == ' ' || item[i] == '\t' || item[i] == '(' {
			return item[:i]
		}
	}
	return item
}
