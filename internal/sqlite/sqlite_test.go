package sqlite

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDecodeVarint(t *testing.T) {
	cases := []struct {
		in   []byte
		want uint64
		n    int
	}{
		{[]byte{0x00}, 0, 1},
		{[]byte{0x7f}, 127, 1},
		{[]byte{0x81, 0x00}, 128, 2},
		{[]byte{0xff, 0x7f}, 16383, 2},
		{[]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, 1, 9},
		// 9-byte varint: the 9th byte contributes all 8 bits.
		{[]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0xff}, 255, 9},
	}
	for _, c := range cases {
		got, n, err := decodeVarint(c.in)
		if err != nil {
			t.Fatalf("decodeVarint(%x): %v", c.in, err)
		}
		if got != c.want || n != c.n {
			t.Errorf("decodeVarint(%x) = (%d, %d), want (%d, %d)", c.in, got, n, c.want, c.n)
		}
	}
	if _, _, err := decodeVarint([]byte{0x80}); err == nil {
		t.Error("truncated varint should fail")
	}
	if _, _, err := decodeVarint(nil); err == nil {
		t.Error("empty varint should fail")
	}
}

func TestDecodeInt(t *testing.T) {
	cases := []struct {
		in   []byte
		want int64
	}{
		{[]byte{0x00}, 0},
		{[]byte{0x7f}, 127},
		{[]byte{0x80}, -128},
		{[]byte{0xff}, -1},
		{[]byte{0x7f, 0xff}, 32767},
		{[]byte{0x80, 0x00}, -32768},
		{[]byte{0x7f, 0xff, 0xff}, 8388607},
		{[]byte{0x80, 0x00, 0x00}, -8388608},
		{[]byte{0x7f, 0xff, 0xff, 0xff}, 2147483647},
		{[]byte{0x80, 0x00, 0x00, 0x00}, -2147483648},
		{[]byte{0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, 9223372036854775807},
		{[]byte{0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}, -9223372036854775808},
	}
	for _, c := range cases {
		if got := decodeInt(c.in); got != c.want {
			t.Errorf("decodeInt(%x) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestDecodeRecord(t *testing.T) {
	// Hand-built record: header len 5, serial types 1 (int8), 7 (float),
	// 29 (text, (29-13)/2 = 8 bytes), 0 (NULL).
	// Body: 0x2a, float64(2.5), "hello!!!".
	payload := []byte{
		0x05, 0x01, 0x07, 0x1d, 0x00,
		0x2a,
		0x40, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		'h', 'e', 'l', 'l', 'o', '!', '!', '!',
	}
	values, err := decodeRecord(payload, 1)
	if err != nil {
		t.Fatalf("decodeRecord: %v", err)
	}
	if len(values) != 4 {
		t.Fatalf("got %d values, want 4", len(values))
	}
	if values[0].Kind != KindInt || values[0].Int != 42 {
		t.Errorf("value 0 = %+v, want int 42", values[0])
	}
	if values[1].Kind != KindFloat || values[1].Float != 2.5 {
		t.Errorf("value 1 = %+v, want float 2.5", values[1])
	}
	if values[2].Kind != KindText || values[2].Text != "hello!!!" {
		t.Errorf("value 2 = %+v, want text hello!!!", values[2])
	}
	if values[3].Kind != KindNull {
		t.Errorf("value 3 = %+v, want NULL", values[3])
	}
}

func TestDecodeRecordSerial08And09(t *testing.T) {
	// Serial types 8 and 9 mean the integers 0 and 1 with no body bytes.
	payload := []byte{0x03, 0x08, 0x09}
	values, err := decodeRecord(payload, 1)
	if err != nil {
		t.Fatalf("decodeRecord: %v", err)
	}
	if len(values) != 2 || values[0].Int != 0 || values[1].Int != 1 {
		t.Errorf("got %+v, want [0 1]", values)
	}
}

func TestDecodeRecordBadSerial(t *testing.T) {
	// Serial type 10 is reserved and must be rejected.
	if _, err := decodeRecord([]byte{0x02, 0x0a}, 1); err == nil {
		t.Error("reserved serial type 10 should fail")
	}
	// Truncated body.
	if _, err := decodeRecord([]byte{0x03, 0x01, 0x04}, 1); err == nil {
		t.Error("truncated record body should fail")
	}
}

func TestDecodeTextUTF16(t *testing.T) {
	// "Hi" in UTF-16le and UTF-16be, plus a surrogate pair (U+1F389 🎉).
	le := []byte{'H', 0, 'i', 0, 0x3c, 0xd8, 0x89, 0xdf}
	if got := decodeText(le, 2); got != "Hi🎉" {
		t.Errorf("UTF-16le decode = %q, want %q", got, "Hi🎉")
	}
	be := []byte{0, 'H', 0, 'i', 0xd8, 0x3c, 0xdf, 0x89}
	if got := decodeText(be, 3); got != "Hi🎉" {
		t.Errorf("UTF-16be decode = %q, want %q", got, "Hi🎉")
	}
}

func TestParseHeaderBadMagic(t *testing.T) {
	if _, err := ParseHeader(make([]byte, 100)); err == nil {
		t.Error("zero header should fail the magic check")
	}
	if _, err := ParseHeader([]byte("short")); err == nil {
		t.Error("short input should fail")
	}
}

func openFixture(t *testing.T, name string) *Database {
	t.Helper()
	db, err := Open(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatalf("Open(%s): %v", name, err)
	}
	return db
}

func TestOpenBasicHeader(t *testing.T) {
	db := openFixture(t, "basic.db")
	h := db.Header
	if h.PageSize != 4096 {
		t.Errorf("page size = %d, want 4096", h.PageSize)
	}
	if h.Encoding != 1 || h.EncodingName() != "UTF-8" {
		t.Errorf("encoding = %d (%s), want 1 (UTF-8)", h.Encoding, h.EncodingName())
	}
	if h.SchemaFormat != 4 {
		t.Errorf("schema format = %d, want 4", h.SchemaFormat)
	}
	if db.PageCount() != 4 {
		t.Errorf("page count = %d, want 4", db.PageCount())
	}
}

func TestSchema(t *testing.T) {
	db := openFixture(t, "basic.db")
	schema, err := db.Schema()
	if err != nil {
		t.Fatalf("Schema: %v", err)
	}
	byName := map[string]SchemaEntry{}
	for _, e := range schema {
		byName[e.Name] = e
	}
	if byName["users"].Type != "table" || byName["users"].RootPage == 0 {
		t.Errorf("users entry = %+v", byName["users"])
	}
	if byName["idx_users_name"].Type != "index" {
		t.Errorf("idx_users_name entry = %+v", byName["idx_users_name"])
	}
	if byName["adult_users"].Type != "view" || byName["adult_users"].RootPage != 0 {
		t.Errorf("adult_users entry = %+v", byName["adult_users"])
	}
	if !bytes.Contains([]byte(byName["users"].SQL), []byte("CREATE TABLE users")) {
		t.Errorf("users SQL = %q", byName["users"].SQL)
	}
}

func TestTables(t *testing.T) {
	db := openFixture(t, "basic.db")
	tables, err := db.Tables()
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	byName := map[string]TableInfo{}
	for _, tb := range tables {
		byName[tb.Name] = tb
	}
	if byName["users"].RowCount != 5 {
		t.Errorf("users row count = %d, want 5", byName["users"].RowCount)
	}
	if byName["empty_table"].RowCount != 0 {
		t.Errorf("empty_table row count = %d, want 0", byName["empty_table"].RowCount)
	}
	wantCols := []string{"id", "name", "age", "score", "bio", "nick"}
	gotCols := byName["users"].Columns
	if len(gotCols) != len(wantCols) {
		t.Fatalf("users columns = %v, want %v", gotCols, wantCols)
	}
	for i := range wantCols {
		if gotCols[i] != wantCols[i] {
			t.Errorf("column %d = %q, want %q", i, gotCols[i], wantCols[i])
		}
	}
}

func TestDumpBasic(t *testing.T) {
	db := openFixture(t, "basic.db")
	cols, rows, err := db.Dump("users")
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if len(cols) != 6 {
		t.Fatalf("columns = %v", cols)
	}
	if len(rows) != 5 {
		t.Fatalf("got %d rows, want 5", len(rows))
	}
	// Row 1: every type present.
	r := rows[0]
	if r.RowID != 1 || r.Values[1].Text != "Ada Lovelace" || r.Values[2].Int != 36 ||
		r.Values[3].Float != 9.5 || !bytes.Equal(r.Values[4].Blob, []byte{0, 1, 2, 0xff}) ||
		r.Values[5].Text != "ada" {
		t.Errorf("row 1 = %+v", r)
	}
	// Row 2: NULL blob and NULL nick.
	if rows[1].Values[4].Kind != KindNull || rows[1].Values[5].Kind != KindNull {
		t.Errorf("row 2 NULLs = %+v", rows[1].Values)
	}
	// Row 4: multibyte text and empty blob / empty string.
	if rows[3].Values[1].Text != "Björk Guðmundsdóttir" {
		t.Errorf("row 4 name = %q", rows[3].Values[1].Text)
	}
	if rows[3].Values[4].Kind != KindBlob || len(rows[3].Values[4].Blob) != 0 {
		t.Errorf("row 4 bio = %+v", rows[3].Values[4])
	}
	// Row 5: negative age, huge float, 32-byte blob.
	if rows[4].Values[2].Int != -1 || rows[4].Values[3].Float != 1e300 {
		t.Errorf("row 5 = %+v", rows[4].Values)
	}
	if len(rows[4].Values[4].Blob) != 32 {
		t.Errorf("row 5 blob len = %d, want 32", len(rows[4].Values[4].Blob))
	}
}

func TestDumpUnknownTable(t *testing.T) {
	db := openFixture(t, "basic.db")
	if _, _, err := db.Dump("no_such_table"); err == nil {
		t.Error("dumping a missing table should fail")
	}
}

func TestTypesFixture(t *testing.T) {
	db := openFixture(t, "types.db")
	_, rows, err := db.Dump("vals")
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if len(rows) != 14 {
		t.Fatalf("got %d rows, want 14", len(rows))
	}
	// Spot-check the extreme integers (serial types 1-6 incl. 24/48-bit).
	if rows[6].Values[1].Int != 8388607 || rows[7].Values[1].Int != -8388608 {
		t.Errorf("24-bit ints: %d, %d", rows[6].Values[1].Int, rows[7].Values[1].Int)
	}
	if rows[10].Values[1].Int != 1099511627775 || rows[11].Values[1].Int != -1099511627776 {
		t.Errorf("48-bit ints: %d, %d", rows[10].Values[1].Int, rows[11].Values[1].Int)
	}
	if rows[12].Values[1].Int != 9223372036854775807 || rows[13].Values[1].Int != -9223372036854775808 {
		t.Errorf("64-bit ints: %d, %d", rows[12].Values[1].Int, rows[13].Values[1].Int)
	}
	// Float extremes and multibyte text.
	if rows[6].Values[2].Float != 1.7976931348623157e308 {
		t.Errorf("max float = %v", rows[6].Values[2].Float)
	}
	if rows[3].Values[3].Text != "ünïcödé ✓" {
		t.Errorf("unicode text = %q", rows[3].Values[3].Text)
	}
	if len(rows[3].Values[4].Blob) != 256 {
		t.Errorf("256-byte blob len = %d", len(rows[3].Values[4].Blob))
	}
	if rows[6].Values[3].Text != "emoji 🎉" {
		t.Errorf("emoji text = %q", rows[6].Values[3].Text)
	}
	// NULL blob stays NULL.
	if rows[5].Values[4].Kind != KindNull {
		t.Errorf("row 6 blob = %+v, want NULL", rows[5].Values[4])
	}
}

func TestBigFixtureInteriorAndOverflow(t *testing.T) {
	db := openFixture(t, "big.db")
	if db.Header.PageSize != 1024 {
		t.Fatalf("page size = %d, want 1024", db.Header.PageSize)
	}
	tables, err := db.Tables()
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	var logs *TableInfo
	for i := range tables {
		if tables[i].Name == "logs" {
			logs = &tables[i]
		}
	}
	if logs == nil {
		t.Fatal("logs table missing")
	}
	if logs.RowCount != 501 {
		t.Errorf("logs row count = %d, want 501 (interior b-tree pages)", logs.RowCount)
	}
	_, rows, err := db.Dump("logs")
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if len(rows) != 501 {
		t.Fatalf("dumped %d rows, want 501", len(rows))
	}
	// The overflow row: 9000-char text and 7000-byte blob.
	last := rows[500]
	if len(last.Values[1].Text) != 9000 {
		t.Errorf("overflow text len = %d, want 9000", len(last.Values[1].Text))
	}
	if len(last.Values[2].Blob) != 7000 {
		t.Errorf("overflow blob len = %d, want 7000", len(last.Values[2].Blob))
	}
	if rows[0].RowID != 1 || rows[499].RowID != 500 || rows[500].RowID != 501 {
		t.Errorf("rowids out of order: %d, %d, %d", rows[0].RowID, rows[499].RowID, rows[500].RowID)
	}
}

func TestUTF16Fixture(t *testing.T) {
	db := openFixture(t, "utf16.db")
	if db.Header.EncodingName() != "UTF-16le" {
		t.Fatalf("encoding = %s, want UTF-16le", db.Header.EncodingName())
	}
	_, rows, err := db.Dump("notes")
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[1].Values[1].Text != "Ünïcodé" || rows[1].Values[2].Text != "emoji 🎉 and CJK 汉字" {
		t.Errorf("row 2 = %+v", rows[1].Values)
	}
}

func TestCheckHealthy(t *testing.T) {
	for _, name := range []string{"basic.db", "types.db", "big.db", "utf16.db"} {
		db := openFixture(t, name)
		if issues := db.Check(); len(issues) != 0 {
			t.Errorf("%s: check found issues: %+v", name, issues)
		}
	}
}

func TestCheckCorrupt(t *testing.T) {
	dir := t.TempDir()
	// Bad magic.
	bad := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(bad, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad); err == nil {
		t.Error("zero-filled file should fail to open")
	}
	// Truncated real database: chop the file mid-page.
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "basic.db"))
	if err != nil {
		t.Fatal(err)
	}
	trunc := filepath.Join(dir, "trunc.db")
	if err := os.WriteFile(trunc, raw[:5000], 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := Open(trunc)
	if err != nil {
		t.Fatalf("truncated file should still open (header intact): %v", err)
	}
	issues := db.Check()
	if len(issues) == 0 {
		t.Error("truncated file should fail check")
	}
}

func TestColumnNames(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)", []string{"id", "name"}},
		{`CREATE TABLE t ("weird name" TEXT, [bracket] INT, ` + "`tick` REAL)", []string{"weird name", "bracket", "tick"}},
		{"CREATE TABLE t (a INT, b TEXT, PRIMARY KEY (a), UNIQUE (b), CHECK (a > 0))", []string{"a", "b"}},
		{"CREATE TABLE t (id INTEGER, data BLOB DEFAULT (x'00'), note TEXT)", []string{"id", "data", "note"}},
		{"CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, x TEXT NOT NULL DEFAULT 'a,b')", []string{"id", "x"}},
		{"not sql at all", nil},
	}
	for _, c := range cases {
		got := columnNames(c.sql)
		if len(got) != len(c.want) {
			t.Errorf("columnNames(%q) = %v, want %v", c.sql, got, c.want)
			continue
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("columnNames(%q)[%d] = %q, want %q", c.sql, i, got[i], c.want[i])
			}
		}
	}
}

func TestLocalPayloadSize(t *testing.T) {
	// Table leaf, usable 4096: payloads up to 4061 stay local.
	if got := localPayloadSize(100, 4096, true); got != 100 {
		t.Errorf("small table payload local = %d, want 100", got)
	}
	if got := localPayloadSize(4061, 4096, true); got != 4061 {
		t.Errorf("boundary table payload local = %d, want 4061", got)
	}
	// A huge payload spills: local part must be < payload and > 0.
	if got := localPayloadSize(9000, 1024, true); got >= 9000 || got <= 0 {
		t.Errorf("spilled table payload local = %d, want in (0, 9000)", got)
	}
	// Index b-tree uses the 64/255 threshold.
	if got := localPayloadSize(100, 4096, false); got != 100 {
		t.Errorf("small index payload local = %d, want 100", got)
	}
}
