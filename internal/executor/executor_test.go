package executor

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/sql/parser"
	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/types"
)

// --- helpers ----------------------------------------------------------------

// openDB ouvre (ou rouvre) la base stockée dans path avec un pool de 16 frames
// et renvoie un exécuteur prêt à l'emploi. closeDB simule un arrêt propre
// (FlushAll puis fermeture du fichier) ; elle est idempotente.
func openDB(t *testing.T, path string) (*Executor, func()) {
	t.Helper()
	dm, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := buffer.New(dm, 16)
	cat, err := catalog.Open(pool)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	closed := false
	closeDB := func() {
		if closed {
			return
		}
		closed = true
		if err := pool.FlushAll(); err != nil {
			t.Fatalf("FlushAll: %v", err)
		}
		if err := dm.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	return New(cat), closeDB
}

// newExec : une base neuve dans un dossier temporaire.
func newExec(t *testing.T) *Executor {
	t.Helper()
	e, closeDB := openDB(t, filepath.Join(t.TempDir(), "test.db"))
	t.Cleanup(closeDB)
	return e
}

// lit construit un littéral : lit(int64(1)), lit("a"), lit(true), lit(nil).
func lit(v any) ast.Expr { return &ast.Literal{Value: v} }

func col(name string) ast.Expr { return &ast.ColumnRef{Name: name} }

func star() []ast.Expr { return []ast.Expr{&ast.Star{}} }

// createUsers : CREATE TABLE users (id INT, name TEXT, active BOOLEAN)
func createUsers() *ast.CreateTableStmt {
	return &ast.CreateTableStmt{Name: "users", Columns: []ast.ColumnDef{
		{Name: "id", Type: "INT"},
		{Name: "name", Type: "TEXT"},
		{Name: "active", Type: "BOOLEAN"},
	}}
}

func insertUsers(rows ...[]ast.Expr) *ast.InsertStmt {
	return &ast.InsertStmt{Table: "users", Rows: rows}
}

func userRow(id int64, name string, active bool) []ast.Expr {
	return []ast.Expr{lit(id), lit(name), lit(active)}
}

func selectFrom(table string, cols ...ast.Expr) *ast.SelectStmt {
	if len(cols) == 0 {
		cols = star()
	}
	return &ast.SelectStmt{Columns: cols, Table: table}
}

func mustExec(t *testing.T, e *Executor, stmt ast.Statement) *Result {
	t.Helper()
	res, err := e.Execute(stmt)
	if err != nil {
		t.Fatalf("Execute(%T): %v", stmt, err)
	}
	if res == nil {
		t.Fatalf("Execute(%T) returned a nil result without error", stmt)
	}
	return res
}

// withUsers : une base neuve avec la table users créée.
func withUsers(t *testing.T) *Executor {
	t.Helper()
	e := newExec(t)
	mustExec(t, e, createUsers())
	return e
}

func vals(v ...types.Value) []types.Value { return v }

// --- helpers internes (fonctions non exportées) -----------------------------

// TestColumnsFromDefs : types transformés, noms de types insensibles à la casse,
// ordre conservé ; un type inconnu est ErrUnknownType.
func TestColumnsFromDefs(t *testing.T) {
	got, err := columnsFromDefs([]ast.ColumnDef{
		{Name: "a", Type: "INT"}, {Name: "b", Type: "varchar"},
		{Name: "c", Type: "Boolean"}, {Name: "d", Type: "BIGINT", NotNull: true, PrimaryKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []catalog.Column{
		{Name: "a", Type: types.Int}, {Name: "b", Type: types.Text},
		{Name: "c", Type: types.Bool}, {Name: "d", Type: types.Int},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("columnsFromDefs = %v; want %v", got, want)
	}
	for _, typ := range []string{"FLOAT", "", "INTT"} {
		if _, err := columnsFromDefs([]ast.ColumnDef{{Name: "a", Type: typ}}); !errors.Is(err, ErrUnknownType) {
			t.Errorf("type %q: err = %v; want ErrUnknownType", typ, err)
		}
	}
}

// TestExprToValue : la table de conversion littéral -> valeur.
func TestExprToValue(t *testing.T) {
	ok := []struct {
		e    ast.Expr
		typ  types.Type
		want types.Value
	}{
		{lit(int64(7)), types.Int, types.NewInt(7)},
		{lit(int64(-7)), types.Int, types.NewInt(-7)},
		{lit("x"), types.Text, types.NewText("x")},
		{lit(""), types.Text, types.NewText("")},
		{lit(true), types.Bool, types.NewBool(true)},
		{lit(false), types.Bool, types.NewBool(false)},
		{lit(nil), types.Int, types.Null()},
		{lit(nil), types.Text, types.Null()},
		{lit(nil), types.Bool, types.Null()},
	}
	for _, tt := range ok {
		got, err := exprToValue(tt.e, tt.typ)
		if err != nil || got != tt.want {
			t.Errorf("exprToValue(%v, %v) = %v, %v; want %v", tt.e, tt.typ, got, err, tt.want)
		}
	}
	mismatch := []struct {
		e   ast.Expr
		typ types.Type
	}{
		{lit("1"), types.Int},
		{lit(true), types.Int},
		{lit(int64(1)), types.Text},
		{lit(int64(1)), types.Bool},
		{lit("true"), types.Bool},
		{lit(1.5), types.Int}, // pas de type flottant
		{lit(1), types.Int},   // un int Go, pas un int64 : le parser ne produit que des int64
		{lit(int64(1)), types.Invalid},
	}
	for _, tt := range mismatch {
		if _, err := exprToValue(tt.e, tt.typ); !errors.Is(err, ErrTypeMismatch) {
			t.Errorf("exprToValue(%v, %v): err = %v; want ErrTypeMismatch", tt.e, tt.typ, err)
		}
	}
	for _, e := range []ast.Expr{col("id"), &ast.Star{}, &ast.BinaryExpr{Op: "+", Left: lit(int64(1)), Right: lit(int64(2))}, nil} {
		if _, err := exprToValue(e, types.Int); !errors.Is(err, ErrUnsupported) {
			t.Errorf("exprToValue(%T): err = %v; want ErrUnsupported", e, err)
		}
	}
}

// TestSchemaTypes : les types des colonnes, dans l'ordre.
func TestSchemaTypes(t *testing.T) {
	e := withUsers(t)
	tbl, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	want := []types.Type{types.Int, types.Text, types.Bool}
	if got := schemaTypes(tbl); !reflect.DeepEqual(got, want) {
		t.Errorf("schemaTypes = %v; want %v", got, want)
	}
}

// --- CREATE TABLE -----------------------------------------------------------

// TestCreateTable : la table existe ensuite dans le catalogue, avec ses
// colonnes ; le résultat est vide.
func TestCreateTable(t *testing.T) {
	e := newExec(t)
	res := mustExec(t, e, createUsers())
	if len(res.Columns) != 0 || len(res.Rows) != 0 || res.Affected != 0 {
		t.Errorf("CREATE TABLE returned a non-empty result: %+v", res)
	}
	tbl, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	want := []catalog.Column{{Name: "id", Type: types.Int}, {Name: "name", Type: types.Text}, {Name: "active", Type: types.Bool}}
	if !reflect.DeepEqual(tbl.Columns, want) {
		t.Errorf("Columns = %v; want %v", tbl.Columns, want)
	}
}

// TestCreateTableErrors : type inconnu, doublon et schémas invalides.
func TestCreateTableErrors(t *testing.T) {
	e := withUsers(t)
	tests := []struct {
		name string
		stmt *ast.CreateTableStmt
		want error
	}{
		{"unknown type", &ast.CreateTableStmt{Name: "t", Columns: []ast.ColumnDef{{Name: "a", Type: "FLOAT"}}}, ErrUnknownType},
		{"duplicate table", createUsers(), catalog.ErrTableExists},
		{"no column", &ast.CreateTableStmt{Name: "t"}, catalog.ErrInvalidSchema},
		{"empty name", &ast.CreateTableStmt{Name: "", Columns: []ast.ColumnDef{{Name: "a", Type: "INT"}}}, catalog.ErrInvalidSchema},
		{"duplicate column", &ast.CreateTableStmt{Name: "t", Columns: []ast.ColumnDef{{Name: "a", Type: "INT"}, {Name: "a", Type: "TEXT"}}}, catalog.ErrInvalidSchema},
	}
	for _, tt := range tests {
		if _, err := e.Execute(tt.stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v; want %v", tt.name, err, tt.want)
		}
	}
	// aucune de ces tentatives n'a créé quelque chose
	if got := len(e.cat.ListTables()); got != 1 {
		t.Errorf("%d tables after the failed CREATE TABLE; want 1 (users)", got)
	}
}

// --- INSERT + SELECT * ------------------------------------------------------

// TestInsertSelectStar : le cas de base, bout en bout.
func TestInsertSelectStar(t *testing.T) {
	e := withUsers(t)
	res := mustExec(t, e, insertUsers(userRow(1, "alice", true), userRow(2, "bob", false), userRow(3, "carol", true)))
	if res.Affected != 3 {
		t.Errorf("Affected = %d; want 3", res.Affected)
	}
	got := mustExec(t, e, selectFrom("users"))
	if want := []string{"id", "name", "active"}; !reflect.DeepEqual(got.Columns, want) {
		t.Errorf("Columns = %v; want %v", got.Columns, want)
	}
	want := [][]types.Value{
		vals(types.NewInt(1), types.NewText("alice"), types.NewBool(true)),
		vals(types.NewInt(2), types.NewText("bob"), types.NewBool(false)),
		vals(types.NewInt(3), types.NewText("carol"), types.NewBool(true)),
	}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("Rows = %v; want %v", got.Rows, want)
	}
	if got.Affected != 0 {
		t.Errorf("a SELECT must not set Affected, got %d", got.Affected)
	}
}

// TestInsertAcrossStatements : plusieurs INSERT, l'ordre d'insertion est conservé.
func TestInsertAcrossStatements(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, insertUsers(userRow(1, "a", true)))
	mustExec(t, e, insertUsers(userRow(2, "b", true)))
	got := mustExec(t, e, selectFrom("users"))
	if len(got.Rows) != 2 || got.Rows[0][0] != types.NewInt(1) || got.Rows[1][0] != types.NewInt(2) {
		t.Errorf("Rows = %v; want ids 1 then 2", got.Rows)
	}
}

// TestInsertColumnList : INSERT INTO users (name, id) VALUES ('x', 9) : les
// valeurs suivent la liste, la colonne non citée vaut NULL.
func TestInsertColumnList(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, &ast.InsertStmt{
		Table:   "users",
		Columns: []string{"name", "id"},
		Rows:    [][]ast.Expr{{lit("x"), lit(int64(9))}},
	})
	got := mustExec(t, e, selectFrom("users"))
	want := [][]types.Value{vals(types.NewInt(9), types.NewText("x"), types.Null())}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("Rows = %v; want %v", got.Rows, want)
	}
}

// TestInsertNull : NULL explicite, dans une colonne de chaque type, distinct
// de 0, "" et false.
func TestInsertNull(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, insertUsers(
		[]ast.Expr{lit(nil), lit(nil), lit(nil)},
		[]ast.Expr{lit(int64(0)), lit(""), lit(false)},
	))
	got := mustExec(t, e, selectFrom("users"))
	want := [][]types.Value{
		vals(types.Null(), types.Null(), types.Null()),
		vals(types.NewInt(0), types.NewText(""), types.NewBool(false)),
	}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("Rows = %v; want %v", got.Rows, want)
	}
}

// TestInsertErrors : chaque cas renvoie la bonne erreur et n'insère rien.
func TestInsertErrors(t *testing.T) {
	e := withUsers(t)
	tests := []struct {
		name string
		stmt *ast.InsertStmt
		want error
	}{
		{"unknown table", &ast.InsertStmt{Table: "nope", Rows: [][]ast.Expr{userRow(1, "a", true)}}, catalog.ErrTableNotFound},
		{"too few values", insertUsers([]ast.Expr{lit(int64(1)), lit("a")}), ErrValueCount},
		{"too many values", insertUsers([]ast.Expr{lit(int64(1)), lit("a"), lit(true), lit(true)}), ErrValueCount},
		{"text in an int column", insertUsers([]ast.Expr{lit("1"), lit("a"), lit(true)}), ErrTypeMismatch},
		{"float in an int column", insertUsers([]ast.Expr{lit(1.5), lit("a"), lit(true)}), ErrTypeMismatch},
		{"int in a text column", insertUsers([]ast.Expr{lit(int64(1)), lit(int64(2)), lit(true)}), ErrTypeMismatch},
		{"int in a bool column", insertUsers([]ast.Expr{lit(int64(1)), lit("a"), lit(int64(1))}), ErrTypeMismatch},
		{"column reference as a value", insertUsers([]ast.Expr{lit(int64(1)), col("name"), lit(true)}), ErrUnsupported},
		{"unknown column", &ast.InsertStmt{Table: "users", Columns: []string{"id", "nope"}, Rows: [][]ast.Expr{{lit(int64(1)), lit("a")}}}, ErrUnknownColumn},
		{"column listed twice", &ast.InsertStmt{Table: "users", Columns: []string{"id", "id"}, Rows: [][]ast.Expr{{lit(int64(1)), lit(int64(2))}}}, ErrDuplicateColumn},
		{"values do not match the column list", &ast.InsertStmt{Table: "users", Columns: []string{"id", "name"}, Rows: [][]ast.Expr{{lit(int64(1))}}}, ErrValueCount},
	}
	for _, tt := range tests {
		if _, err := e.Execute(tt.stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v; want %v", tt.name, err, tt.want)
		}
	}
	if got := mustExec(t, e, selectFrom("users")); len(got.Rows) != 0 {
		t.Errorf("failed INSERTs left %d rows in the table", len(got.Rows))
	}
}

// TestInsertIsAtomic : si la 3e ligne est invalide, les 2 premières ne sont
// pas insérées (toutes les lignes sont validées avant la première écriture).
func TestInsertIsAtomic(t *testing.T) {
	e := withUsers(t)
	_, err := e.Execute(insertUsers(
		userRow(1, "a", true),
		userRow(2, "b", true),
		[]ast.Expr{lit("not an int"), lit("c"), lit(true)},
	))
	if !errors.Is(err, ErrTypeMismatch) {
		t.Fatalf("err = %v; want ErrTypeMismatch", err)
	}
	if got := mustExec(t, e, selectFrom("users")); len(got.Rows) != 0 {
		t.Errorf("%d rows inserted by a failing statement; want 0", len(got.Rows))
	}
}

// --- SELECT -----------------------------------------------------------------

// TestSelectEmptyTable : une table vide renvoie ses colonnes et aucune ligne,
// sans erreur.
func TestSelectEmptyTable(t *testing.T) {
	e := withUsers(t)
	got := mustExec(t, e, selectFrom("users"))
	if want := []string{"id", "name", "active"}; !reflect.DeepEqual(got.Columns, want) {
		t.Errorf("Columns = %v; want %v", got.Columns, want)
	}
	if len(got.Rows) != 0 {
		t.Errorf("Rows = %v; want none", got.Rows)
	}
}

// TestSelectProjection : SELECT name, id : colonnes dans l'ordre demandé ; une
// colonne peut être choisie plusieurs fois.
func TestSelectProjection(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, insertUsers(userRow(1, "alice", true), userRow(2, "bob", false)))

	got := mustExec(t, e, selectFrom("users", col("name"), col("id")))
	if want := []string{"name", "id"}; !reflect.DeepEqual(got.Columns, want) {
		t.Errorf("Columns = %v; want %v", got.Columns, want)
	}
	want := [][]types.Value{
		vals(types.NewText("alice"), types.NewInt(1)),
		vals(types.NewText("bob"), types.NewInt(2)),
	}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("Rows = %v; want %v", got.Rows, want)
	}

	got = mustExec(t, e, selectFrom("users", col("id"), col("id")))
	if want := []string{"id", "id"}; !reflect.DeepEqual(got.Columns, want) {
		t.Errorf("Columns = %v; want %v", got.Columns, want)
	}
	if len(got.Rows) != 2 || len(got.Rows[0]) != 2 || got.Rows[0][0] != got.Rows[0][1] {
		t.Errorf("Rows = %v; want each row to repeat the id", got.Rows)
	}
}

// TestSelectErrors : table inconnue, colonne inconnue, et ce qui n'est pas
// encore supporté.
func TestSelectErrors(t *testing.T) {
	e := withUsers(t)
	tests := []struct {
		name string
		stmt *ast.SelectStmt
		want error
	}{
		{"unknown table", selectFrom("nope"), catalog.ErrTableNotFound},
		{"unknown column", selectFrom("users", col("nope")), ErrUnknownColumn},
		{"unknown column next to *", selectFrom("users", &ast.Star{}, col("nope")), ErrUnknownColumn},
		{"where clause", &ast.SelectStmt{Columns: star(), Table: "users", Where: &ast.BinaryExpr{Op: "=", Left: col("id"), Right: lit(int64(1))}}, ErrUnsupported},
		{"literal in the select list", selectFrom("users", lit(int64(1))), ErrUnsupported},
	}
	for _, tt := range tests {
		if _, err := e.Execute(tt.stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v; want %v", tt.name, err, tt.want)
		}
	}
}

// TestSelectStarNextToColumns : * peut être suivi de colonnes (SELECT *, id).
func TestSelectStarNextToColumns(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, insertUsers(userRow(1, "alice", true)))
	got := mustExec(t, e, selectFrom("users", &ast.Star{}, col("id")))
	if want := []string{"id", "name", "active", "id"}; !reflect.DeepEqual(got.Columns, want) {
		t.Errorf("Columns = %v; want %v", got.Columns, want)
	}
	if len(got.Rows) != 1 || len(got.Rows[0]) != 4 {
		t.Errorf("Rows = %v; want one row of 4 values", got.Rows)
	}
}

// --- le reste ---------------------------------------------------------------

// TestExecuteUnsupported : une instruction nil est refusée proprement.
func TestExecuteUnsupported(t *testing.T) {
	e := newExec(t)
	if _, err := e.Execute(nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Execute(nil): err = %v; want ErrUnsupported", err)
	}
}

// TestTablesAreIndependent : deux tables, les lignes ne se mélangent pas.
func TestTablesAreIndependent(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, &ast.CreateTableStmt{Name: "tags", Columns: []ast.ColumnDef{{Name: "label", Type: "TEXT"}}})
	mustExec(t, e, insertUsers(userRow(1, "alice", true)))
	mustExec(t, e, &ast.InsertStmt{Table: "tags", Rows: [][]ast.Expr{{lit("go")}, {lit("sql")}}})

	if got := mustExec(t, e, selectFrom("users")); len(got.Rows) != 1 {
		t.Errorf("users has %d rows; want 1", len(got.Rows))
	}
	got := mustExec(t, e, selectFrom("tags"))
	want := [][]types.Value{vals(types.NewText("go")), vals(types.NewText("sql"))}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("tags rows = %v; want %v", got.Rows, want)
	}
}

// TestPersistAcrossReopen : après un arrêt propre et une réouverture, la table
// et ses lignes (NULL compris) sont toujours là, et on peut continuer à insérer.
func TestPersistAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	e, closeDB := openDB(t, path)
	defer closeDB()
	mustExec(t, e, createUsers())
	mustExec(t, e, insertUsers(userRow(1, "alice", true), []ast.Expr{lit(int64(2)), lit(nil), lit(false)}))
	closeDB()

	e, closeDB2 := openDB(t, path)
	defer closeDB2()
	got := mustExec(t, e, selectFrom("users"))
	want := [][]types.Value{
		vals(types.NewInt(1), types.NewText("alice"), types.NewBool(true)),
		vals(types.NewInt(2), types.Null(), types.NewBool(false)),
	}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Fatalf("after reopen: Rows = %v; want %v", got.Rows, want)
	}
	mustExec(t, e, insertUsers(userRow(3, "carol", true)))
	if got := mustExec(t, e, selectFrom("users")); len(got.Rows) != 3 || got.Rows[2][0] != types.NewInt(3) {
		t.Errorf("after reopen and insert: Rows = %v; want 3 rows ending with id 3", got.Rows)
	}
}

// TestManyRows : assez de lignes pour remplir plusieurs pages du heap ; toutes
// reviennent, dans l'ordre d'insertion.
func TestManyRows(t *testing.T) {
	e := withUsers(t)
	const n = 600
	name := strings.Repeat("x", 50)
	for i := 0; i < n; i += 100 { // plusieurs INSERT de 100 lignes
		rows := make([][]ast.Expr, 0, 100)
		for j := i; j < i+100; j++ {
			rows = append(rows, userRow(int64(j), name, j%2 == 0))
		}
		if res := mustExec(t, e, insertUsers(rows...)); res.Affected != 100 {
			t.Fatalf("Affected = %d; want 100", res.Affected)
		}
	}
	got := mustExec(t, e, selectFrom("users"))
	if len(got.Rows) != n {
		t.Fatalf("%d rows; want %d", len(got.Rows), n)
	}
	for i, r := range got.Rows {
		if r[0] != types.NewInt(int64(i)) || r[1] != types.NewText(name) || r[2] != types.NewBool(i%2 == 0) {
			t.Fatalf("row %d = %v", i, r)
		}
	}
}

// TestRepeatedSelectNoPinLeak : garde-fou contre les pages épinglées en fuite.
// Le pool n'a que 16 frames ; si SELECT ou INSERT laissait une page épinglée à
// chaque appel, les appels suivants finiraient par échouer faute de frame libre.
func TestRepeatedSelectNoPinLeak(t *testing.T) {
	e := withUsers(t)
	name := strings.Repeat("y", 200)
	for i := 0; i < 100; i++ { // plusieurs pages
		mustExec(t, e, insertUsers(userRow(int64(i), name, true)))
	}
	for i := 0; i < 60; i++ {
		got, err := e.Execute(selectFrom("users"))
		if err != nil {
			t.Fatalf("SELECT #%d: %v", i, err)
		}
		if len(got.Rows) != 100 {
			t.Fatalf("SELECT #%d returned %d rows; want 100", i, len(got.Rows))
		}
	}
	for i := 0; i < 60; i++ { // et les INSERT refusés ne doivent rien laisser d'épinglé non plus
		if _, err := e.Execute(insertUsers([]ast.Expr{lit("bad"), lit("x"), lit(true)})); !errors.Is(err, ErrTypeMismatch) {
			t.Fatalf("bad INSERT #%d: err = %v", i, err)
		}
	}
	if _, err := e.Execute(selectFrom("users")); err != nil {
		t.Fatalf("final SELECT: %v", err)
	}
}

// TestResultIsIndependentOfStorage : modifier le résultat d'un SELECT ne change
// pas ce qu'un SELECT suivant renvoie.
func TestResultIsIndependentOfStorage(t *testing.T) {
	e := withUsers(t)
	mustExec(t, e, insertUsers(userRow(1, "alice", true)))
	first := mustExec(t, e, selectFrom("users"))
	first.Rows[0][1] = types.NewText("changed")
	first.Rows = nil
	second := mustExec(t, e, selectFrom("users"))
	if len(second.Rows) != 1 || second.Rows[0][1] != types.NewText("alice") {
		t.Errorf("second SELECT = %v; want the original row", second.Rows)
	}
}

// run parses a SQL string and executes it: the whole chain from text to rows.
func run(t *testing.T, e *Executor, sql string) *Result {
	t.Helper()
	stmt, err := parser.Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	return mustExec(t, e, stmt)
}

func TestSQLEndToEnd(t *testing.T) {
	e := newExec(t)
	run(t, e, "CREATE TABLE users (id INT PRIMARY KEY, name TEXT NOT NULL, active BOOL)")
	res := run(t, e, "INSERT INTO users VALUES (1, 'alice', true), (2, 'bob', false)")
	if res.Affected != 2 {
		t.Errorf("Affected = %d, want 2", res.Affected)
	}
	run(t, e, "INSERT INTO users (name, id) VALUES ('carol', -3)")

	res = run(t, e, "SELECT name, id FROM users")
	if !reflect.DeepEqual(res.Columns, []string{"name", "id"}) {
		t.Errorf("Columns = %v", res.Columns)
	}
	want := [][]types.Value{
		vals(types.NewText("alice"), types.NewInt(1)),
		vals(types.NewText("bob"), types.NewInt(2)),
		vals(types.NewText("carol"), types.NewInt(-3)),
	}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Errorf("Rows = %v, want %v", res.Rows, want)
	}

	// the column that was not listed is NULL
	res = run(t, e, "SELECT active FROM users")
	if got := res.Rows[2][0]; !got.IsNull() {
		t.Errorf("active of carol = %v, want NULL", got)
	}
}
