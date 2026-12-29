package repositories

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"core/models"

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

// Only allow the database functions used in our conditions and projections.
type scalarKind uint8

const (
	scalarLower scalarKind = iota + 1
	scalarTrim
	scalarCoalesce
)

type scalarFunction struct {
	kind scalarKind
	args []any
}

func (fn scalarFunction) Build(b clause.Builder) {
	switch fn.kind {
	case scalarLower:
		b.WriteString("LOWER(")
	case scalarTrim:
		b.WriteString("TRIM(")
	case scalarCoalesce:
		b.WriteString("COALESCE(")
	default:
		b.AddError(gorm.ErrInvalidData)
		return
	}
	b.AddVar(b, fn.args...)
	b.WriteByte(')')
}

func lower(name string) clause.Expression {
	return scalarFunction{scalarLower, []any{column(name)}}
}

type comparisonOperator uint8

const (
	opEqual comparisonOperator = iota + 1
	opNotEqual
	opAdd
	opLike
)

type comparison struct {
	left     clause.Expression
	operator comparisonOperator
	right    any
}

// GORM comparisons call WriteQuoted on their left operand. A Statement
// normally quotes a custom expression as an identifier instead of building it.
type expressionBuilder struct{ clause.Builder }

func (b expressionBuilder) WriteQuoted(value any) {
	if expression, ok := value.(clause.Expression); ok {
		expression.Build(b.Builder)
		return
	}
	b.Builder.WriteQuoted(value)
}

func (c comparison) Build(b clause.Builder) {
	if c.left == nil {
		b.AddError(gorm.ErrInvalidData)
		return
	}
	predicate := clause.Eq{Column: c.left, Value: c.right}
	switch c.operator {
	case opEqual:
		predicate.Build(expressionBuilder{b})
	case opNotEqual:
		clause.Neq(predicate).Build(expressionBuilder{b})
	case opAdd:
		c.left.Build(b)
		b.WriteString(" + ")
		b.AddVar(b, c.right)
	case opLike:
		clause.Like(predicate).Build(expressionBuilder{b})
	default:
		b.AddError(gorm.ErrInvalidData)
	}
}

func lowerEq(name string, value any) clause.Expression {
	return comparison{lower(name), opEqual, value}
}

func lowerIn(name string, values []string) clause.Expression {
	// clause.Eq binds a string slice as an IN list, including the empty case.
	return lowerEq(name, values)
}

func trimmed(name string) clause.Expression {
	return scalarFunction{scalarTrim, []any{column(name)}}
}

func nonBlank(name string) clause.Expression {
	return comparison{trimmed(name), opNotEqual, ""}
}

func increment(name string) clause.Expression {
	return comparison{field(name), opAdd, 1}
}

// A unique key serializes even the first transaction for a missing resource.
// Keep the row across commits so subsequent callers lock the same identity.
// Hash the input to bound key lengths and avoid persisting emails or addresses.
func lockTransactionKey(ctx context.Context, tx *gorm.DB, key string) error {
	if tx == nil {
		return gorm.ErrInvalidDB
	}
	digest := sha256.Sum256([]byte(key))
	lock := models.TransactionLock{Key: hex.EncodeToString(digest[:])}
	db := tx.WithContext(ctx)
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&lock).Error; err != nil {
		return err
	}
	return db.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Take(&lock, eq("key", lock.Key)).Error
}

func orZero(expr clause.Expression) clause.Expression {
	return scalarFunction{scalarCoalesce, []any{expr, 0}}
}

func joinOn(table, left, right string) clause.From {
	return clause.From{Joins: []clause.Join{{
		Type: clause.InnerJoin, Table: clause.Table{Name: table},
		ON: clause.Where{Exprs: []clause.Expression{eq(left, column(right))}},
	}}}
}

func likeFold(name, pattern string) clause.Expression {
	return comparison{lower(name), opLike, strings.ToLower(pattern)}
}

func likeMatch(name, pattern string) clause.Like {
	return clause.Like{Column: column(name), Value: pattern}
}
