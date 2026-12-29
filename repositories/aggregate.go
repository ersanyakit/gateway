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

// Only native integer counters use SUM. Monetary values are stored as
// strings and are accumulated as arbitrary-precision integers in Go.
type aggregateKind uint8

const (
	countRows aggregateKind = iota + 1
	maximum
	sumCounters
)

type aggregate struct {
	kind   aggregateKind
	source clause.Column
	alias  string
}

func rowCount(alias string) clause.Expression {
	return aggregate{kind: countRows, alias: alias}
}

func maxColumn(name, alias string) clause.Expression {
	return aggregate{maximum, column(name), alias}
}

func (a aggregate) Build(b clause.Builder) {
	switch a.kind {
	case countRows:
		b.WriteString("COUNT(")
		b.WriteByte('*')
	case maximum:
		b.WriteString("MAX(")
		b.WriteQuoted(a.source)
	case sumCounters:
		b.WriteString("SUM(")
		b.WriteQuoted(a.source)
	default:
		b.AddError(gorm.ErrInvalidData)
		return
	}
	b.WriteByte(')')
	if a.alias != "" {
		b.WriteByte(' ')
		b.WriteQuoted(clause.Column{Name: a.alias})
	}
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
