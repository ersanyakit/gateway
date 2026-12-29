package repositories

import (
	"context"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Column names are repository constants. Values are bound by GORM, including
// zero values (chain ID 0, false and the empty string are meaningful).
func column(name string) clause.Column {
	if table, field, qualified := strings.Cut(name, "."); qualified {
		return clause.Column{Table: table, Name: field}
	}
	return clause.Column{Name: name}
}

func eq(name string, value any) clause.Eq   { return clause.Eq{Column: column(name), Value: value} }
func ne(name string, value any) clause.Neq  { return clause.Neq(eq(name, value)) }
func lt(name string, value any) clause.Lt   { return clause.Lt(eq(name, value)) }
func lte(name string, value any) clause.Lte { return clause.Lte(eq(name, value)) }
func gt(name string, value any) clause.Gt   { return clause.Gt(eq(name, value)) }
func gte(name string, value any) clause.Gte { return clause.Gte(eq(name, value)) }
func in[T any](name string, values []T) clause.IN {
	args := make([]any, len(values))
	for i := range values {
		args[i] = values[i]
	}
	return clause.IN{Column: column(name), Values: args}
}

func asc(name string) clause.OrderByColumn { return clause.OrderByColumn{Column: column(name)} }
func desc(name string) clause.OrderByColumn {
	return clause.OrderByColumn{Column: column(name), Desc: true}
}

// PostgreSQL scalar functions used in GORM conditions and projections.
type scalarFunction struct {
	name string
	args []any
}

func (fn scalarFunction) Build(b clause.Builder) {
	b.WriteString(fn.name)
	b.WriteByte('(')
	b.AddVar(b, fn.args...)
	b.WriteByte(')')
}

func lower(name string) clause.Expression {
	return scalarFunction{"LOWER", []any{column(name)}}
}

type comparison struct {
	left     clause.Expression
	operator string
	right    any
}

func (c comparison) Build(b clause.Builder) {
	c.left.Build(b)
	b.WriteString(c.operator)
	b.AddVar(b, c.right)
}

func lowerEq(name string, value any) clause.Expression {
	return comparison{lower(name), " = ", value}
}

func lowerIn[T any](name string, values []T) clause.Expression {
	return comparison{lower(name), " IN ", values}
}

func trimmed(name string) clause.Expression {
	return scalarFunction{"TRIM", []any{column(name)}}
}

func nonBlank(name string) clause.Expression {
	return comparison{trimmed(name), " <> ", ""}
}

func increment(name string) clause.Expression {
	return comparison{field(name), " + ", 1}
}

// Preserve PostgreSQL transaction-scoped locks even for keys for which no row
// exists yet. A scalar projection does not need a FROM table. Use the same
// hashtext key as previous releases so rolling upgrades serialize correctly.
func lockTransactionKey(ctx context.Context, tx *gorm.DB, key string) error {
	hash := scalarFunction{"hashtext", []any{key}}
	lock := scalarFunction{"pg_advisory_xact_lock", []any{hash}}
	projection := project(lock)
	query := tx.WithContext(ctx).Set("gateway:transaction-lock", key).Clauses(projection)
	query.Statement.BuildClauses = []string{projection.Name()}
	var result struct {
		Locked string `gorm:"column:pg_advisory_xact_lock"`
	}
	return query.Find(&result).Error
}

func orZero(expr clause.Expression) clause.Expression {
	return scalarFunction{"COALESCE", []any{expr, 0}}
}

func joinOn(table, left, right string) clause.From {
	return clause.From{Joins: []clause.Join{{
		Type: clause.InnerJoin, Table: clause.Table{Name: table},
		ON: clause.Where{Exprs: []clause.Expression{eq(left, column(right))}},
	}}}
}

func ilike(name, pattern string) clause.Expression {
	return comparison{field(name), " ILIKE ", pattern}
}

func likeMatch(name, pattern string) clause.Like {
	return clause.Like{Column: column(name), Value: pattern}
}
