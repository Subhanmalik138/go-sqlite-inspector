package sqlite

import (
	"encoding/binary"
	"fmt"
)

// B-tree page types, from the file format specification.
const (
	pageInteriorIndex = 0x02
	pageInteriorTable = 0x05
	pageLeafIndex     = 0x0a
	pageLeafTable     = 0x0d
)

// pageHeader is the 8-byte (leaf) or 12-byte (interior) header of a b-tree page.
type pageHeader struct {
	typ              byte
	firstFreeblock   uint16
	cellCount        uint16
	cellContentStart int // 0 in the file means 65536
	fragmentedFree   byte
	rightmost        uint32 // interior pages only
}

func (p pageHeader) isInterior() bool {
	return p.typ == pageInteriorIndex || p.typ == pageInteriorTable
}

func (p pageHeader) isTable() bool {
	return p.typ == pageInteriorTable || p.typ == pageLeafTable
}

func (p pageHeader) headerLen() int {
	if p.isInterior() {
		return 12
	}
	return 8
}

// parsePageHeader decodes a b-tree page header. off is the offset of the
// page header inside the page (100 for page 1, 0 for every other page).
func parsePageHeader(page []byte, off int) (pageHeader, error) {
	if len(page)-off < 8 {
		return pageHeader{}, fmt.Errorf("page too small for a b-tree header: %d bytes", len(page)-off)
	}
	h := pageHeader{
		typ:              page[off],
		firstFreeblock:   binary.BigEndian.Uint16(page[off+1 : off+3]),
		cellCount:        binary.BigEndian.Uint16(page[off+3 : off+5]),
		cellContentStart: int(binary.BigEndian.Uint16(page[off+5 : off+7])),
		fragmentedFree:   page[off+7],
	}
	switch h.typ {
	case pageInteriorIndex, pageInteriorTable, pageLeafIndex, pageLeafTable:
	default:
		return pageHeader{}, fmt.Errorf("unknown b-tree page type 0x%02x", h.typ)
	}
	if h.isInterior() {
		if len(page)-off < 12 {
			return pageHeader{}, fmt.Errorf("interior page too small for a b-tree header: %d bytes", len(page)-off)
		}
		h.rightmost = binary.BigEndian.Uint32(page[off+8 : off+12])
	}
	if h.cellContentStart == 0 {
		h.cellContentStart = 65536
	}
	return h, nil
}

// cellPointers returns the offsets of the cells on a page, from the cell
// pointer array that follows the page header.
func cellPointers(page []byte, h pageHeader, off int) ([]uint16, error) {
	start := off + h.headerLen()
	if len(page) < start+int(h.cellCount)*2 {
		return nil, fmt.Errorf("cell pointer array overruns page: %d cells", h.cellCount)
	}
	ptrs := make([]uint16, h.cellCount)
	for i := range ptrs {
		ptrs[i] = binary.BigEndian.Uint16(page[start+i*2 : start+i*2+2])
	}
	return ptrs, nil
}

// localPayloadSize returns how many bytes of a payload of total length p are
// stored in the cell itself on a page with usable size u. The rest, if any,
// lives on overflow pages. The formula differs between table and index
// b-trees; isTable selects the table variant.
func localPayloadSize(p, u int, isTable bool) int {
	if isTable {
		x := u - 35
		if p <= x {
			return p
		}
		m := ((u - 12) * 32 / 255) - 23
		k := m + ((p - m) % (u - 4))
		if k <= x {
			return k
		}
		return m
	}
	x := ((u - 12) * 64 / 255) - 23
	if p <= x {
		return p
	}
	m := ((u - 12) * 32 / 255) - 23
	k := m + ((p - m) % (u - 4))
	if k <= x {
		return k
	}
	return m
}

// readOverflow follows an overflow chain starting at pageNo and returns the
// remaining payload bytes. Each overflow page holds a 4-byte next-page
// number followed by usableSize-4 bytes of payload.
func (db *Database) readOverflow(pageNo uint32, want int) ([]byte, error) {
	out := make([]byte, 0, want)
	seen := map[uint32]bool{}
	for pageNo != 0 && len(out) < want {
		if seen[pageNo] {
			return nil, fmt.Errorf("overflow chain loops at page %d", pageNo)
		}
		seen[pageNo] = true
		page, err := db.page(pageNo)
		if err != nil {
			return nil, fmt.Errorf("overflow page %d: %w", pageNo, err)
		}
		if len(page) < 4 {
			return nil, fmt.Errorf("overflow page %d too small", pageNo)
		}
		next := binary.BigEndian.Uint32(page[0:4])
		chunk := page[4:]
		if len(chunk) > db.usableSize-4 {
			chunk = chunk[:db.usableSize-4]
		}
		if len(out)+len(chunk) > want {
			chunk = chunk[:want-len(out)]
		}
		out = append(out, chunk...)
		pageNo = next
	}
	if len(out) < want {
		return nil, fmt.Errorf("overflow chain ended early: got %d of %d bytes", len(out), want)
	}
	return out, nil
}

// readPayload returns the full payload for a cell whose local part starts at
// cell[0:localLen]. If the payload spilled, overflowPage is the number of the
// first overflow page (0 when the whole payload is local).
func (db *Database) readPayload(cell []byte, localLen, totalLen int, overflowPage uint32) ([]byte, error) {
	if localLen >= totalLen {
		return cell[:totalLen], nil
	}
	if overflowPage == 0 {
		return nil, fmt.Errorf("payload of %d bytes claims %d local bytes but has no overflow page", totalLen, localLen)
	}
	rest, err := db.readOverflow(overflowPage, totalLen-localLen)
	if err != nil {
		return nil, err
	}
	full := make([]byte, 0, totalLen)
	full = append(full, cell[:localLen]...)
	full = append(full, rest...)
	return full, nil
}

// parseTableLeafCell decodes one cell of a leaf table page into its rowid and
// full record payload.
func (db *Database) parseTableLeafCell(page []byte, off int) (int64, []byte, error) {
	payloadLen64, n, err := decodeVarint(page[off:])
	if err != nil {
		return 0, nil, fmt.Errorf("cell payload length: %w", err)
	}
	payloadLen := int(payloadLen64)
	off += n
	rowid64, n, err := decodeVarint(page[off:])
	if err != nil {
		return 0, nil, fmt.Errorf("cell rowid: %w", err)
	}
	off += n
	if off > len(page) {
		return 0, nil, fmt.Errorf("cell starts past the end of the page")
	}
	localLen := localPayloadSize(payloadLen, db.usableSize, true)
	// localLen bytes of payload must be present in the page; the overflow
	// page number follows them when the payload spilled.
	if off+localLen > len(page) {
		return 0, nil, fmt.Errorf("cell payload overruns page: need %d local bytes at offset %d", localLen, off)
	}
	var overflowPage uint32
	if localLen < payloadLen {
		if off+localLen+4 > len(page) {
			return 0, nil, fmt.Errorf("cell overflow pointer overruns page at offset %d", off+localLen)
		}
		overflowPage = binary.BigEndian.Uint32(page[off+localLen : off+localLen+4])
	}
	payload, err := db.readPayload(page[off:off+localLen], localLen, payloadLen, overflowPage)
	if err != nil {
		return 0, nil, err
	}
	return int64(rowid64), payload, nil
}

// parseTableInteriorCell decodes one cell of an interior table page into its
// child page number and divider rowid.
func parseTableInteriorCell(page []byte, off int) (uint32, int64, error) {
	if off+4 > len(page) {
		return 0, 0, fmt.Errorf("interior cell overruns page at offset %d", off)
	}
	child := binary.BigEndian.Uint32(page[off : off+4])
	rowid64, _, err := decodeVarint(page[off+4:])
	if err != nil {
		return 0, 0, fmt.Errorf("interior cell rowid: %w", err)
	}
	return child, int64(rowid64), nil
}

// parseIndexInteriorCell decodes one cell of an interior index page and
// returns its child page number. Unlike table cells, an index interior cell
// starts with the 4-byte child page number, followed by the payload-size
// varint and the payload itself (with a 4-byte overflow page number after
// the local payload when the payload spilled).
func (db *Database) parseIndexInteriorCell(page []byte, off int) (uint32, error) {
	if off+4 > len(page) {
		return 0, fmt.Errorf("index cell overruns page at offset %d", off)
	}
	child := binary.BigEndian.Uint32(page[off : off+4])
	payloadLen64, n, err := decodeVarint(page[off+4:])
	if err != nil {
		return 0, fmt.Errorf("index cell payload length: %w", err)
	}
	payloadLen := int(payloadLen64)
	end := off + 4 + n + localPayloadSize(payloadLen, db.usableSize, false)
	if localPayloadSize(payloadLen, db.usableSize, false) < payloadLen {
		end += 4 // overflow page number
	}
	if end > len(page) {
		return 0, fmt.Errorf("index cell overruns page at offset %d", off)
	}
	return child, nil
}
