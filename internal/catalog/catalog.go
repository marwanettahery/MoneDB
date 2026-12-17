package catalog

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/types"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// Errors returned by the Catalog.
var (
	// ErrTableExists is returned by CreateTable when the name is already used.
	ErrTableExists = errors.New("catalog: table already exists")
	// ErrTableNotFound is returned when a table name is unknown.
	ErrTableNotFound = errors.New("catalog: table not found")
	// ErrInvalidSchema is returned by CreateTable for an empty table name, no
	// column, an empty or duplicated column name, or a column of type types.Invalid.
	ErrInvalidSchema = errors.New("catalog: invalid schema")
	// ErrCorrupt is returned when the stored metadata cannot be decoded.
	ErrCorrupt = errors.New("catalog: corrupt metadata")
)

// SystemRelID is the RelID of the system heap file, the one that holds the
// descriptions of the tables. The tables have the IDs 1, 2, 3...: 0 is not one.
const SystemRelID uint32 = 0

// SystemPage is the page that holds the first page of the catalog's own heap
// file. On a brand new database file it is the very first page allocated (ID 0).
const SystemPage page.ID = 0

// Column describes one column of a table.
type Column struct {
	Name string
	Type types.Type
}

// Table describes one table: its schema and where its rows are stored.
type Table struct {
	// ID is the RelID of the table: a number that identifies it, stable for as
	// long as the table exists (it is stored with the table description, and
	// does not change when the database is reopened). It is never 0, and two
	// tables never share it, including a table that was dropped earlier in the
	// same session. The write-ahead log refers to a table by this number, never
	// by its name.
	ID uint32
	// Name is the table name (case-sensitive).
	Name string
	// Columns are the table columns, in declaration order.
	Columns []Column
	// FirstPage is the first page of the table's heap file.
	FirstPage page.ID

	heap *heap.File
}

// Heap returns the heap file that stores the rows of the table.
func (t *Table) Heap() *heap.File {

	return t.heap

}

// ColumnIndex returns the position of the column called name, and false if the
// table has no such column.
func (t *Table) ColumnIndex(name string) (int, bool) {
	for i, col := range t.Columns {
		if col.Name == name {
			return i, true
		}
	}
	return -1, false
}

// Catalog keeps the metadata of every table of the database. It is itself
// stored in a heap file (the "system table"), so it persists like any other
// data and is reloaded when the database is reopened.
type Catalog struct {
	pool   *buffer.Pool
	system *heap.File          // le heap système (page 0) qui stocke les descriptions
	tables map[string]*Table   // nom -> table (schéma + heap)
	rids   map[string]heap.RID // nom -> RID de son tuple dans le heap système
	nextID uint32              //  l'ID que recevra la prochaine table créée
	mu     sync.Mutex          // plus tard, quand tu géreras la concurrence
}

// Open loads the catalog from pool. On an empty database file it creates the
// system heap file (first page = SystemPage); otherwise it reads every table
// description stored in it and reopens each table's heap file.
func Open(pool *buffer.Pool) (*Catalog, error) {
	c := &Catalog{}
	c.mu = sync.Mutex{}
	c.nextID = 1
	if pool.NumPages() == 0 { // bd vide
		h, err := heap.New(pool, SystemRelID)
		if err != nil {
			return nil, err
		}
		if h.FirstPage() != SystemPage {
			return nil, fmt.Errorf("catalog: system heap starts at page %d, want %d", h.FirstPage(), SystemPage)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pool = pool
		c.system = h
		c.tables = make(map[string]*Table)
		c.rids = map[string]heap.RID{}

	} else {
		h, err := heap.Open(pool, SystemPage, SystemRelID)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pool = pool
		c.system = h
		c.tables = make(map[string]*Table)
		c.rids = map[string]heap.RID{}
		it := h.Scan()
		defer it.Close()
		for it.Next() {
			rid, tuple := it.Tuple()
			table, err := decodeTable(tuple)
			if err != nil {
				return nil, err
			}
			if _, exists := c.tables[table.Name]; exists {
				return nil, ErrCorrupt
			}
			table.heap, err = heap.Open(pool, table.FirstPage, table.ID)
			if err != nil {
				return nil, err
			}
			c.tables[table.Name] = table
			c.rids[table.Name] = rid
			if table.ID >= c.nextID {
				c.nextID = table.ID + 1
			}
		}
		if err := it.Err(); err != nil {
			return nil, err
		}
	}
	return c, nil

}

// CreateTable registers a new table and allocates its heap file. The
// description is persisted in the system heap. It returns ErrTableExists if
// the name is taken and ErrInvalidSchema if the schema is not valid.
//
// With a Logger (a transaction), the change is logged: a CreateTable record
// (the table, for replication) and the records of the insert of its description
// in the system heap (the page, for recovery), and nothing is changed if a record
// cannot be written. With a nil Logger, nothing is logged.
func (c *Catalog) CreateTable(tx heap.Logger, name string, columns []Column) (*Table, error) {
	err := validateSchema(name, columns)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.tables[name]; exists {
		return nil, ErrTableExists
	}
	id := c.nextID
	h, err := heap.New(c.pool, id)
	if err != nil {
		return nil, err
	}
	firstPage := h.FirstPage()
	table := &Table{ID: id, Name: name, FirstPage: firstPage, heap: h, Columns: slices.Clone(columns)}
	c.nextID++
	if tx != nil {
		cols := make([]wal.Column, len(columns))
		for i, col := range columns {
			cols[i] = wal.Column{Name: col.Name, Type: uint8(col.Type)}
		}
		if _, err := tx.Append(wal.CreateTable{RelID: id, FirstPage: uint32(firstPage), Name: name, Columns: cols}); err != nil {
			return nil, err
		}
	}
	catalogRID, err := c.system.Insert(tx, encodeTable(table))
	if err != nil {
		return nil, err
	}
	c.rids[table.Name] = catalogRID
	c.tables[name] = table

	return table, nil
}

// GetTable returns the table called name, or ErrTableNotFound.
func (c *Catalog) GetTable(name string) (*Table, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	table, ok := c.tables[name]
	if !ok {
		return nil, ErrTableNotFound
	}
	return table, nil
}

// DropTable removes the table from the catalog (its description is deleted
// from the system heap), or returns ErrTableNotFound. The name can then be
// reused. Freeing the pages of the table's heap is out of scope for now.
//
// With a Logger, a DropTable record and the records of the delete of the
// description in the system heap are logged, as for CreateTable. A table that
// does not exist logs nothing.
func (c *Catalog) DropTable(tx heap.Logger, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	table, ok := c.tables[name]
	if !ok {
		return ErrTableNotFound
	}
	if tx != nil {
		if _, err := tx.Append(wal.DropTable{RelID: table.ID}); err != nil {
			return err
		}
	}
	if err := c.system.Delete(tx, c.rids[name]); err != nil {
		return err
	}
	delete(c.tables, name)
	delete(c.rids, name)
	return nil
}

// ListTables returns every table, sorted by name.
func (c *Catalog) ListTables() []*Table {
	c.mu.Lock()
	defer c.mu.Unlock()
	tables := make([]*Table, 0)
	for _, table := range c.tables {
		tables = append(tables, table)
	}
	sort.Slice(tables, func(i, j int) bool {
		return tables[i].Name < tables[j].Name
	})
	return tables
}

// encodeTable serializes the description of t (name, columns, first page)
// into the bytes stored as one tuple of the system heap.
func encodeTable(t *Table) []byte {
	b := make([]byte, 0)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(t.Name)))
	b = append(b, []byte(t.Name)...)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(t.Columns)))
	for _, col := range t.Columns {
		b = binary.LittleEndian.AppendUint16(b, uint16(len(col.Name)))
		b = append(b, []byte(col.Name)...)
		b = append(b, uint8(col.Type))
	}
	b = binary.LittleEndian.AppendUint32(b, uint32(t.FirstPage))
	b = binary.LittleEndian.AppendUint32(b, t.ID)
	return b
}

// decodeTable is the inverse of encodeTable. It returns ErrCorrupt if b is
// truncated or malformed.
func decodeTable(b []byte) (*Table, error) {
	t := &Table{}
	t.Columns = make([]Column, 0)
	if len(b) < 2 {
		return nil, ErrCorrupt
	}
	lenTableName := int(binary.LittleEndian.Uint16(b))
	b = b[2:]
	if len(b) < lenTableName {
		return nil, ErrCorrupt
	}
	t.Name = string(b[0:lenTableName])
	b = b[lenTableName:]
	if len(b) < 2 {
		return nil, ErrCorrupt
	}
	NumCols := binary.LittleEndian.Uint16(b)
	b = b[2:]
	for i := 0; i < int(NumCols); i++ { // Wow pay attention here or u will overflow
		if len(b) < 2 {
			return nil, ErrCorrupt
		}
		lenColName := int(binary.LittleEndian.Uint16(b))
		b = b[2:]
		if len(b) < lenColName {
			return nil, ErrCorrupt
		}
		colName := string(b[0:lenColName])
		b = b[lenColName:]
		if len(b) < 1 {
			return nil, ErrCorrupt
		}
		colType := b[0]
		b = b[1:]
		t.Columns = append(t.Columns, Column{Name: colName, Type: types.Type(colType)})
	}
	if len(b) < 8 {
		return nil, ErrCorrupt
	}
	t.FirstPage = page.ID(binary.LittleEndian.Uint32(b))
	t.ID = binary.LittleEndian.Uint32(b[4:])
	return t, nil
}
func validateSchema(name string, columns []Column) error {

	if name == "" || len(name) > 65535 || len(columns) == 0 {
		return ErrInvalidSchema
	}
	seen := make(map[string]bool)
	for _, col := range columns {
		if len(col.Name) == 0 || len(col.Name) > 65535 || col.Type == types.Invalid {
			return ErrInvalidSchema
		}
		if _, ok := seen[col.Name]; ok {
			return ErrInvalidSchema
		}
		seen[col.Name] = true
	}
	return nil
}
