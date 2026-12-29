package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Parse the source directly so tests and files behind optional build tags
// follow the same policy. Comments, documentation and example strings are
// not executable calls.
func TestGORMQueryPolicy(t *testing.T) {
	files := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".cache", "third_party", "vendor", "static", "node_modules", "generated":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		if ast.IsGenerated(file) {
			return nil
		}
		// Swag and the legacy contract generator also emit a nonstandard
		// generation marker at the beginning of the file.
		if len(file.Comments) > 0 && files.Position(file.Comments[0].Pos()).Line <= 5 {
			header := file.Comments[0].Text()
			if strings.Contains(header, "Code generated") && strings.Contains(header, "DO NOT EDIT") {
				return nil
			}
		}
		checkGORMCalls(file, func(n ast.Node, problem string) {
			t.Errorf("%s: %s, use GORM models and typed clauses", files.Position(n.Pos()), problem)
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var gormIdentifier = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*\.)*([A-Za-z_][A-Za-z0-9_]*|\*)$`)
var queryStatement = regexp.MustCompile(`(?i)^\s*(select|insert|update|delete|with|alter|drop|create|truncate|call|begin|show|set)\b[\s(]`)

func checkGORMCalls(file *ast.File, report func(ast.Node, string)) {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(path)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = path
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch expr := n.(type) {
		case *ast.CompositeLit:
			typ, ok := expr.Type.(*ast.SelectorExpr)
			if !ok || imports[gormReceiver(typ.X)] != "gorm.io/gorm/clause" {
				break
			}
			switch typ.Sel.Name {
			case "Expr", "NamedExpr":
				report(typ, "raw clause expression")
			case "Column", "Table":
				for _, elt := range expr.Elts {
					if field, ok := elt.(*ast.KeyValueExpr); ok && gormReceiver(field.Key) == "Raw" && gormReceiver(field.Value) != "false" {
						report(field, "unquoted GORM identifier")
					}
				}
			}
		case *ast.CallExpr:
			sel, ok := expr.Fun.(*ast.SelectorExpr)
			if !ok || len(expr.Args) == 0 {
				break
			}
			receiver := gormReceiver(sel.X)
			// Package functions such as slog.Group and syscall.Exec do not
			// refer to a database, even in files that also import GORM.
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				if path := imports[id.Name]; path != "" && path != "gorm.io/gorm" {
					break
				}
			}
			method, args := sel.Sel.Name, expr.Args
			switch method {
			case "Exec", "ExecContext", "Raw", "QueryContext", "QueryRow", "QueryRowContext", "PrepareContext":
				if _, callback := args[0].(*ast.FuncLit); method != "Raw" || !callback {
					report(sel.Sel, "direct "+method+" call")
				}
			case "Expr":
				if imports[receiver] == "gorm.io/gorm" {
					report(sel.Sel, "raw GORM expression")
				}
			case "Query", "Prepare":
				// Fiber contexts and net/url also have Query methods.
				text, _ := gormString(args[0], 0)
				if databaseReceiver(sel.X, imports) || queryStatement.MatchString(text) {
					report(sel.Sel, "direct database "+method+" call")
				}
			case "Where", "Or", "Not", "Having", "First", "Last", "Take", "Find", "Delete", "FirstOrCreate", "FirstOrInit", "Preload":
				switch method {
				case "Where", "Or", "Not", "Having":
				default:
					args = args[1:] // skip destination, model or preload association
				}
				if len(args) > 0 {
					if _, ok := gormString(args[0], 0); ok {
						report(args[0], "text condition in "+method)
					}
				}
			case "Select", "Distinct", "Order", "Group", "Table", "Joins", "InnerJoins", "Pluck", "Omit":
				if method != "Select" && method != "Distinct" && method != "Omit" {
					args = args[:1]
				}
				for _, arg := range args {
					names := []ast.Expr{arg}
					if list, ok := arg.(*ast.CompositeLit); ok {
						if _, ok := list.Type.(*ast.ArrayType); ok {
							names = list.Elts
						}
					}
					for _, name := range names {
						value, ok := gormString(name, 0)
						if !ok || gormIdentifier.MatchString(value) {
							continue
						}
						// Derived table with GORM-bound subquery and alias.
						if method == "Table" && value == "(?) ?" && len(expr.Args) == 3 {
							continue
						}
						report(name, "query fragment in "+method)
					}
				}
			}
		}
		return true
	})
}

func databaseReceiver(receiver ast.Expr, imports map[string]string) bool {
	if id, ok := receiver.(*ast.Ident); ok && id.Obj != nil {
		switch decl := id.Obj.Decl.(type) {
		case *ast.Field:
			if ptr, ok := decl.Type.(*ast.StarExpr); ok {
				if typ, ok := ptr.X.(*ast.SelectorExpr); ok {
					return imports[gormReceiver(typ.X)] == "database/sql"
				}
			}
		case *ast.AssignStmt:
			if len(decl.Rhs) == 1 {
				if call, ok := decl.Rhs[0].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && imports[gormReceiver(sel.X)] == "database/sql" {
						return true
					}
				}
			}
		}
	}
	switch strings.ToLower(gormReceiver(receiver)) {
	case "db", "sqldb", "tx", "conn", "pool", "connpool", "stmt":
		return true
	}
	return false
}

func gormReceiver(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.CallExpr:
		return gormReceiver(x.Fun)
	}
	return ""
}

// Follow local initializers as well as inline literals. Do not interpret
// the string fields of a typed predicate or a model as query fragments.
func gormString(expr ast.Expr, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	switch x := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			value, err := strconv.Unquote(x.Value)
			return value, err == nil
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			left, l := gormString(x.X, depth+1)
			right, r := gormString(x.Y, depth+1)
			return left + right, l || r
		}
	case *ast.CallExpr:
		if gormReceiver(x.Fun) == "Sprintf" && len(x.Args) > 0 {
			return gormString(x.Args[0], depth+1)
		}
	case *ast.Ident:
		if x.Obj == nil {
			break
		}
		switch d := x.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(d.Values) == 1 {
				return gormString(d.Values[0], depth+1)
			}
		case *ast.AssignStmt:
			if len(d.Rhs) == 1 {
				return gormString(d.Rhs[0], depth+1)
			}
		}
	}
	return "", false
}

func TestGORMQueryPolicyExamples(t *testing.T) {
	const header = `package example
import (
	orm "gorm.io/gorm"
	c "gorm.io/gorm/clause"
	store "database/sql"
	"syscall"
)
func f(handle *store.DB) {
	const cond = "id = ?"
`
	for _, test := range []struct {
		receiver, member, arguments string
		blocked                     bool
	}{
		{"tx", "Where", `(c.Eq{Column:"id",Value:"a = b"})`, false},
		{"db", "Select", `("id","merchant_id")`, false},
		{"db", "Table", `("(?) ?", subquery,c.Table{Name:"events"})`, false},
		{"db", "Table", `("pg_catalog.pg_index")`, false},
		{"db", "Joins", `("Merchant")`, false},
		{"ctx", "Query", `("status")`, false},
		{"syscall", "Exec", `(path,argv,env)`, false},
		{"db", "Where", `(cond,id)`, true},
		{"tx", "First", `(&r,cond,id)`, true},
		{"db", "Select", `([]string{"id","sum(amount)"})`, true},
		{"db", "Order", `("id DESC")`, true},
		{"db", "Joins", `("JOIN events ON events.id = eid")`, true},
		{"db", "Raw", "(query)", true},
		{"tx", "Exec", "(query)", true},
		{"orm", "Expr", "(query)", true},
		{"c", "Expr", "{SQL:query}", true},
		{"c", "Column", "{Raw:true}", true},
		{"handle", "Query", "(query)", true},
		{"sqlDB", "QueryRowContext", "(ctx,query)", true},
		{"conn", "ExecContext", "(ctx,query)", true},
	} {
		snippet := test.receiver + "." + test.member + test.arguments
		file, err := parser.ParseFile(token.NewFileSet(), "example.go", header+snippet+"\n}", 0)
		if err != nil {
			t.Fatal(err)
		}
		blocked := false
		checkGORMCalls(file, func(ast.Node, string) { blocked = true })
		if blocked != test.blocked {
			t.Errorf("%s: blocked=%v, want %v", snippet, blocked, test.blocked)
		}
	}
}
