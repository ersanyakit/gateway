package repositories

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Use GORM's SELECT/CommaExpression so the projected fields can be composed
// independently of the query's filters, scopes, joins and grouping. All names
// (including table qualifiers and aliases) go through the dialect's quoting.
func project(fields ...clause.Expression) clause.Select {
	return clause.Select{Expression: clause.CommaExpression{Exprs: fields}}
}

type projectionField clause.Column

func (f projectionField) Build(b clause.Builder) {
	b.WriteQuoted(clause.Column(f))
}

func field(name string) clause.Expression { return projectionField(column(name)) }

type aggregateKind uint8

const (
	numericSum aggregateKind = iota
	countRows
	distinctCount
	minimum
	maximum
)

type aggregate struct {
	kind   aggregateKind
	source clause.Column
	alias  string
}

func sumNumeric(name, alias string) clause.Expression {
	return aggregate{numericSum, column(name), alias}
}

func rowCount(alias string) clause.Expression {
	return aggregate{kind: countRows, alias: alias}
}

func countDistinct(name, alias string) clause.Expression {
	return aggregate{distinctCount, column(name), alias}
}

func minColumn(name, alias string) clause.Expression {
	return aggregate{minimum, column(name), alias}
}

func maxColumn(name, alias string) clause.Expression {
	return aggregate{maximum, column(name), alias}
}

func (a aggregate) Build(b clause.Builder) {
	switch a.kind {
	case numericSum:
		// Amounts are stored as decimal strings. Keep the sum exact even when
		// the result exceeds the width of a native integer.
		b.WriteString("SUM(")
		b.WriteQuoted(a.source)
		b.WriteString("::numeric)::text")
	case countRows:
		b.WriteString("COUNT(*)")
	case distinctCount:
		b.WriteString("COUNT(DISTINCT ")
		b.WriteQuoted(a.source)
		b.WriteByte(')')
	case minimum, maximum:
		if a.kind == minimum {
			b.WriteString("MIN(")
		} else {
			b.WriteString("MAX(")
		}
		b.WriteQuoted(a.source)
		b.WriteByte(')')
	}
	if a.alias != "" {
		b.WriteString(" AS ")
		b.WriteQuoted(clause.Column{Name: a.alias})
	}
}

type postgresPattern struct {
	source  clause.Column
	pattern string
}

func matchesPattern(name, pattern string) clause.Expression {
	return postgresPattern{column(name), pattern}
}

func (p postgresPattern) Build(b clause.Builder) {
	b.WriteQuoted(p.source)
	b.WriteString(" ~ ")
	b.AddVar(b, p.pattern)
}

// GORM binds the nested statement's arguments after the outer statement's
// arguments, including when the subquery itself contains another subquery.
type subqueryExists struct{ query *gorm.DB }

func existsQuery(query *gorm.DB) clause.Expression { return subqueryExists{query} }

func (s subqueryExists) Build(b clause.Builder) {
	b.WriteString("EXISTS (")
	b.AddVar(b, s.query)
	b.WriteByte(')')
}

func aliasedTable(db *gorm.DB, table, alias string) *gorm.DB {
	return db.Clauses(clause.From{Tables: []clause.Table{{Name: table, Alias: alias}}})
}

// chooseValue is a typed CASE expression for atomic upserts. The database
// evaluates the condition against the row locked by the write itself.
type conditionalValue struct {
	condition           clause.Expression
	whenTrue, whenFalse any
}

func chooseValue(condition clause.Expression, whenTrue, whenFalse any) clause.Expression {
	return conditionalValue{condition, whenTrue, whenFalse}
}

func (v conditionalValue) Build(b clause.Builder) {
	b.WriteString("CASE WHEN ")
	v.condition.Build(b)
	b.WriteString(" THEN ")
	b.AddVar(b, v.whenTrue)
	b.WriteString(" ELSE ")
	b.AddVar(b, v.whenFalse)
	b.WriteString(" END")
}
