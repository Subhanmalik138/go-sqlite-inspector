// Package sqlite is a read-only parser for the SQLite database file format.
//
// It implements the on-disk format documented at https://sqlite.org/fileformat2.html:
// the 100-byte database header, b-tree pages (table and index, leaf and
// interior), the record format with its serial types, and overflow pages.
// It deliberately does not execute SQL and never writes to the file — it is
// an inspector, not a database engine.
package sqlite

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf16"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Header
// ---------------------------------------------------------------------------

// Header is the 100-byte database header at the start of every SQLite file.
type Header struct {
	PageSize            int    // bytes per page (1 in the file means 65536)
	WriteVersion        byte   // 1 = legacy, 2 = WAL
	ReadVersion         byte   // 1 = legacy, 2 = WAL
	ReservedSpace       byte   // bytes reserved at the end of each page
	MaxPayloadFraction  byte   // must be 64
	MinPayloadFraction  byte   // must be 32
	LeafPayloadFraction byte   // must be 32
	ChangeCounter       uint32 // incremented on every write transaction
	DatabaseSizePages   uint32 // size of the file in pages
	FreelistTrunkPage   uint32 // first freelist trunk page, 0 if none
	FreelistPages       uint32 // total number of freelist pages
	SchemaCookie        uint32 // incremented on every schema change
	SchemaFormat        uint32 // 1-4
	DefaultCacheSize    uint32 // suggested cache size, signed
	LargestRootPage     uint32 // largest root b-tree page (auto-vacuum only)
	Encoding            uint32 // 1 = UTF-8, 2 = UTF-16le, 3 = UTF-16be
	UserVersion         uint32 // PRAGMA user_version
	IncrementalVacuum   uint32 // PRAGMA incremental_vacuum
	ApplicationID       uint32 // PRAGMA application_id
	VersionValidFor     uint32 // change counter the version-valid-for applies to
	SQLiteVersion       uint32 // SQLITE_VERSION_NUMBER that wrote the file
}

// EncodingName returns a human-readable name for the text encoding.
func (h *Header) EncodingName() string {
	switch h.Encoding {
	case 1:
		return "UTF-8"
	case 2:
		return "UTF-16le"
	case 3:
		return "UTF-16be"
	default:
		return fmt.Sprintf("unknown(%d)", h.Encoding)
	}
}

var errBadMagic = errors.New("not a SQLite database: bad magic header")

// ParseHeader decodes the 100-byte header. b must hold at least 100 bytes.
func ParseHeader(b []byte) (*Header, error) {
	if len(b) < 100 {
		return nil, fmt.Errorf("file too small for a SQLite header: %d bytes", len(b))
	}
	if string(b[:16]) != "SQLite format 3\x00" {
		return nil, errBadMagic
	}
	h := &Header{
		WriteVersion:        b[18],
		ReadVersion:         b[19],
		ReservedSpace:       b[20],
		MaxPayloadFraction:  b[21],
		MinPayloadFraction:  b[22],
		LeafPayloadFraction: b[23],
		ChangeCounter:       binary.BigEndian.Uint32(b[24:28]),
		DatabaseSizePages:   binary.BigEndian.Uint32(b[28:32]),
		FreelistTrunkPage:   binary.BigEndian.Uint32(b[32:36]),
		FreelistPages:       binary.BigEndian.Uint32(b[36:40]),
		SchemaCookie:        binary.BigEndian.Uint32(b[40:44]),
		SchemaFormat:        binary.BigEndian.Uint32(b[44:48]),
		DefaultCacheSize:    binary.BigEndian.Uint32(b[48:52]),
		LargestRootPage:     binary.BigEndian.Uint32(b[52:56]),
		Encoding:            binary.BigEndian.Uint32(b[56:60]),
		UserVersion:         binary.BigEndian.Uint32(b[60:64]),
		IncrementalVacuum:   binary.BigEndian.Uint32(b[64:68]),
		ApplicationID:       binary.BigEndian.Uint32(b[68:72]),
		VersionValidFor:     binary.BigEndian.Uint32(b[92:96]),
		SQLiteVersion:       binary.BigEndian.Uint32(b[96:100]),
	}
	ps := int(binary.BigEndian.Uint16(b[16:18]))
	if ps == 1 {
		ps = 65536
	}
	h.PageSize = ps
	return h, nil
}

// ---------------------------------------------------------------------------
// Varints
// ---------------------------------------------------------------------------

// decodeVarint decodes a SQLite varint: big-endian base-128, at most 9 bytes,
// where the 9th byte (if present) contributes all 8 of its bits. It returns
// the value and the number of bytes consumed.
func decodeVarint(b []byte) (uint64, int, error) {
	var v uint64
	for i := 0; i < 9; i++ {
		if i >= len(b) {
			return 0, 0, errors.New("truncated varint")
		}
		c := b[i]
		if i == 8 {
			v = (v << 8) | uint64(c)
			return v, 9, nil
		}
		v = (v << 7) | uint64(c&0x7f)
		if c&0x80 == 0 {
			return v, i + 1, nil
		}
	}
	return 0, 0, errors.New("varint longer than 9 bytes")
}

// ---------------------------------------------------------------------------
// Records and values
// ---------------------------------------------------------------------------

// Kind is the type of a value stored in a record.
type Kind int

const (
	KindNull Kind = iota
	KindInt
	KindFloat
	KindText
	KindBlob
)

// Value is a single column value decoded from a record.
type Value struct {
	Kind  Kind
	Int   int64
	Float float64
	Text  string
	Blob  []byte
}

// String renders a value the way the text output shows it.
func (v Value) String() string {
	switch v.Kind {
	case KindNull:
		return "NULL"
	case KindInt:
		return fmt.Sprintf("%d", v.Int)
	case KindFloat:
		return fmt.Sprintf("%v", v.Float)
	case KindText:
		return v.Text
	case KindBlob:
		if len(v.Blob) > 16 {
			return fmt.Sprintf("blob(%d bytes) %x…", len(v.Blob), v.Blob[:16])
		}
		return fmt.Sprintf("blob(%d bytes) %x", len(v.Blob), v.Blob)
	default:
		return "?"
	}
}

// serialTypeSize returns the number of payload bytes a serial type occupies.
// A negative size means the serial type is invalid in a record.
func serialTypeSize(serial uint64) (int, bool) {
	switch {
	case serial == 0:
		return 0, true
	case serial >= 1 && serial <= 6:
		return []int{0, 1, 2, 3, 4, 6, 8}[serial], true
	case serial == 7:
		return 8, true
	case serial == 8 || serial == 9:
		return 0, true
	case serial == 10 || serial == 11:
		return -1, false // reserved, must not appear
	case serial >= 12 && serial%2 == 0:
		return int((serial - 12) / 2), true // blob
	default: // serial >= 13 and odd
		return int((serial - 13) / 2), true // text
	}
}

// decodeRecord parses one record payload into its column values. The record
// header is a varint length (including itself) followed by one varint serial
// type per column; the body follows the header.
func decodeRecord(payload []byte, enc uint32) ([]Value, error) {
	hdrLen, n, err := decodeVarint(payload)
	if err != nil {
		return nil, fmt.Errorf("record header length: %w", err)
	}
	if int(hdrLen) < n {
		return nil, fmt.Errorf("record header length %d is smaller than its own varint (%d bytes)", hdrLen, n)
	}
	if int(hdrLen) > len(payload) {
		return nil, fmt.Errorf("record header length %d exceeds payload %d", hdrLen, len(payload))
	}
	hdr := payload[n:int(hdrLen)]
	serials := make([]uint64, 0, 8)
	for len(hdr) > 0 {
		s, m, err := decodeVarint(hdr)
		if err != nil {
			return nil, fmt.Errorf("record serial type: %w", err)
		}
		serials = append(serials, s)
		hdr = hdr[m:]
	}

	values := make([]Value, 0, len(serials))
	body := payload[int(hdrLen):]
	for _, s := range serials {
		size, ok := serialTypeSize(s)
		if !ok {
			return nil, fmt.Errorf("reserved serial type %d", s)
		}
		if size > len(body) {
			return nil, fmt.Errorf("record body truncated: need %d bytes for serial type %d, have %d", size, s, len(body))
		}
		raw := body[:size]
		body = body[size:]
		switch {
		case s == 0:
			values = append(values, Value{Kind: KindNull})
		case s >= 1 && s <= 6:
			values = append(values, Value{Kind: KindInt, Int: decodeInt(raw)})
		case s == 7:
			values = append(values, Value{Kind: KindFloat, Float: decodeFloat(raw)})
		case s == 8:
			values = append(values, Value{Kind: KindInt, Int: 0})
		case s == 9:
			values = append(values, Value{Kind: KindInt, Int: 1})
		case s >= 12 && s%2 == 0:
			cp := make([]byte, len(raw))
			copy(cp, raw)
			values = append(values, Value{Kind: KindBlob, Blob: cp})
		default: // text
			values = append(values, Value{Kind: KindText, Text: decodeText(raw, enc)})
		}
	}
	return values, nil
}

// decodeInt reads a big-endian signed integer of 1, 2, 3, 4, 6 or 8 bytes.
func decodeInt(b []byte) int64 {
	var v int64
	for _, c := range b {
		v = (v << 8) | int64(c)
	}
	// Sign-extend from the width of the stored value.
	if len(b) > 0 && len(b) < 8 && b[0]&0x80 != 0 {
		v -= 1 << uint(8*len(b))
	}
	return v
}

// decodeFloat reads a big-endian IEEE-754 double.
func decodeFloat(b []byte) float64 {
	return math.Float64frombits(binary.BigEndian.Uint64(b))
}

// decodeText converts stored text bytes to a Go string honouring the
// database text encoding.
func decodeText(b []byte, enc uint32) string {
	switch enc {
	case 2: // UTF-16le
		u16 := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			u16 = append(u16, binary.LittleEndian.Uint16(b[i:i+2]))
		}
		return string(utf16.Decode(u16))
	case 3: // UTF-16be
		u16 := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			u16 = append(u16, binary.BigEndian.Uint16(b[i:i+2]))
		}
		return string(utf16.Decode(u16))
	default: // UTF-8
		if utf8.Valid(b) {
			return string(b)
		}
		return string(b) // keep raw bytes; callers see replacement runes
	}
}
