package postgres

import (
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// catalogCall is restricted to the fixed PostgreSQL catalog functions used
// here. GORM handles nested subqueries, column quoting and value binding.
type catalogCall struct {
	name  string
	args  []any
	alias string
}

func (f catalogCall) Build(b clause.Builder) {
	b.WriteQuoted(f.name)
	b.WriteByte('(')
	b.AddVar(b, f.args...)
	b.WriteByte(')')
	if f.alias != "" {
		b.WriteString(" AS ")
		b.WriteQuoted(f.alias)
	}
}

type scalarQuery struct{ query *gorm.DB }

func (q scalarQuery) Build(b clause.Builder) {
	b.WriteByte('(')
	b.AddVar(b, q.query)
	b.WriteByte(')')
}

func CurrentSchema() clause.Expression {
	return catalogCall{name: "current_schema"}
}

func namespaceID(db *gorm.DB) clause.Expression {
	return scalarQuery{db.Table("pg_catalog.pg_namespace").Select("oid").
		Where(clause.Eq{Column: "nspname", Value: CurrentSchema()})}
}

func relationID(db *gorm.DB, name string) clause.Expression {
	return scalarQuery{db.Table("pg_catalog.pg_class").Select("oid").
		Where(map[string]any{"relname": name, "relnamespace": namespaceID(db)})}
}

type Index struct {
	Definition string
	Predicate  string
	Unique     bool   `gorm:"column:indisunique"`
	Columns    string `gorm:"-"`
}

// LookupIndex checks the exact schema and excludes an index still being built
// or left invalid by an interrupted concurrent index build.
func LookupIndex(db *gorm.DB, table, name string) (Index, bool, error) {
	var index Index
	projection := clause.CommaExpression{Exprs: []clause.Expression{
		catalogCall{name: "pg_get_indexdef", args: []any{clause.Column{Name: "indexrelid"}}, alias: "definition"},
		catalogCall{name: "pg_get_expr", args: []any{clause.Column{Name: "indpred"}, clause.Column{Name: "indrelid"}}, alias: "predicate"},
		clause.Select{Columns: []clause.Column{{Name: "indisunique"}}},
	}}
	result := db.Table("pg_catalog.pg_index").
		Where(map[string]any{"indrelid": relationID(db, table), "indexrelid": relationID(db, name),
			"indisvalid": true, "indisready": true}).
		Clauses(clause.Select{Expression: projection}).Scan(&index)
	// Only plain btree column lists qualify as safety indexes. Expressions,
	// non-default operators or different ordering must fail verification.
	if _, fields, ok := strings.Cut(index.Definition, " USING btree ("); ok {
		fields, _, _ = strings.Cut(fields, ") WHERE ")
		index.Columns = strings.ReplaceAll(strings.TrimSuffix(fields, ")"), `"`, "")
	}
	return index, result.RowsAffected == 1, result.Error
}

func ConstraintDefinition(db *gorm.DB, table, name string) (string, bool, error) {
	var definition string
	result := db.Table("pg_catalog.pg_constraint").
		Where(map[string]any{"conrelid": relationID(db, table), "conname": name, "contype": "c", "convalidated": true}).
		Clauses(clause.Select{Expression: catalogCall{name: "pg_get_constraintdef", args: []any{clause.Column{Name: "oid"}}}}).
		Scan(&definition)
	return definition, result.RowsAffected == 1, result.Error
}

func TriggerMatches(db *gorm.DB, table, name, function string) (bool, error) {
	// pg_trigger.tgtype bits for ROW, BEFORE, DELETE, UPDATE (and no others).
	const beforeRowUpdateDelete = 1 | 2 | 8 | 16
	var trigger struct {
		Function uint32 `gorm:"column:tgfoid"`
	}
	result := db.Table("pg_catalog.pg_trigger").Select("tgfoid").Where(map[string]any{
		"tgrelid": relationID(db, table), "tgname": name, "tgisinternal": false, "tgtype": beforeRowUpdateDelete,
		"tgenabled": []string{"O", "A"}, "tgqual": nil, "tgnargs": 0,
	}).Scan(&trigger)
	if result.Error != nil || result.RowsAffected != 1 {
		return false, result.Error
	}
	var body string
	result = db.Table("pg_catalog.pg_proc").Select("prosrc").
		Where(map[string]any{"oid": trigger.Function, "proname": function, "pronamespace": namespaceID(db)}).
		Scan(&body)
	if result.Error != nil || result.RowsAffected != 1 {
		return false, result.Error
	}
	// Compare the complete guard, allowing only whitespace differences in
	// the legacy function. Checking isolated substrings can miss early exits.
	return strings.Join(strings.Fields(body), " ") == strings.Join(strings.Fields(ledgerGuardBody), " "), nil
}

// ChainIDsCurrent checks both sides of the invariant. A legacy sequence or
// identity default could silently assign an unrelated chain to a checkpoint.
func ChainIDsCurrent(db *gorm.DB, ids []int64) (bool, error) {
	var matches int64
	err := db.Table("information_schema.columns").Where(map[string]any{
		"table_schema": CurrentSchema(), "table_name": "chain_states", "column_name": "chain_id",
		"data_type": "bigint", "is_nullable": "NO", "is_identity": "NO", "column_default": nil,
	}).Count(&matches).Error
	if err != nil || matches != 1 {
		return false, err
	}
	definition, found, err := ConstraintDefinition(db, "chain_states", chainIDCheckName)
	if err != nil || !found {
		return false, err
	}
	return chainIDCheckMatches(definition, ids), nil
}

// PostgreSQL deparses IN lists as scalar equality against ANY(ARRAY[...]).
// Check the complete predicate as well as the set, so an extra disjunction
// cannot pass verification merely by containing the expected numeric IDs.
func chainIDCheckMatches(definition string, ids []int64) bool {
	normalized := strings.ToLower(strings.Join(strings.Fields(definition), ""))
	normalized = strings.NewReplacer("::bigint", "", "(", "", ")", "").Replace(normalized)
	values, ok := strings.CutPrefix(normalized, "checkchain_id=anyarray[")
	if !ok {
		return false
	}
	values, ok = strings.CutSuffix(values, "]")
	if !ok || len(ids) == 0 {
		return false
	}
	expected := make(map[int64]bool, len(ids))
	for _, id := range ids {
		expected[id] = true
	}
	for _, field := range strings.Split(values, ",") {
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil || !expected[id] {
			return false
		}
		delete(expected, id)
	}
	return len(expected) == 0
}
