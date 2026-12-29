package database

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// GORM's parameter filter protects bound values. Driver errors, literals in
// statements and connection failures can still contain customer data.
type databaseLogger struct{ logger.Interface }

func newDatabaseLogger(writer logger.Writer) databaseLogger {
	return databaseLogger{logger.New(writer, logger.Config{
		LogLevel:                  logger.Error,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      true,
	})}
}

func (l databaseLogger) LogMode(level logger.LogLevel) logger.Interface {
	return databaseLogger{l.Interface.LogMode(level)}
}

// GORM checks for this optional interface on the outermost logger.
func (l databaseLogger) ParamsFilter(ctx context.Context, query string, args ...any) (string, []any) {
	if filter, ok := l.Interface.(gorm.ParamsFilter); ok {
		return filter.ParamsFilter(ctx, query, args...)
	}
	return query, nil
}

func (l databaseLogger) Trace(ctx context.Context, begin time.Time, query func() (string, int64), err error) {
	if err != nil {
		err = databaseDiagnostic{err}
	}
	l.Interface.Trace(ctx, begin, func() (string, int64) {
		statement, rows := query()
		verb, _, _ := strings.Cut(strings.TrimSpace(statement), " ")
		switch verb {
		case "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP", "BEGIN", "COMMIT", "ROLLBACK":
			return "operation=" + verb, rows
		default:
			return "operation=other", rows
		}
	}, err)
}

// Startup and callback errors bypass Trace. Never forward arbitrary formats
// or arguments, even if a session uses db.Debug().
func (l databaseLogger) Error(ctx context.Context, _ string, args ...any) {
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			l.Interface.Error(ctx, "%s", databaseDiagnostic{err})
			return
		}
	}
	l.Interface.Error(ctx, "database operation failed")
}

func (l databaseLogger) Warn(ctx context.Context, _ string, _ ...any) {
	l.Interface.Warn(ctx, "database warning")
}

func (l databaseLogger) Info(ctx context.Context, _ string, _ ...any) {
	l.Interface.Info(ctx, "database info")
}

type databaseDiagnostic struct{ cause error }

func (d databaseDiagnostic) Unwrap() error { return d.cause }

func (d databaseDiagnostic) Error() string {
	var driverError interface{ SQLState() string }
	switch {
	case errors.As(d.cause, &driverError):
		code := driverError.SQLState()
		if len(code) == 5 && strings.Trim(code, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
			return "database operation failed sqlstate=" + code
		}
	case errors.Is(d.cause, context.Canceled):
		return "database operation canceled"
	case errors.Is(d.cause, context.DeadlineExceeded):
		return "database operation timed out"
	}
	return "database operation failed"
}
