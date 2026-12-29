package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type testDriverError struct {
	error
	code string
}

func (e *testDriverError) SQLState() string { return e.code }

func TestDatabaseLoggerProtectsQueryAndDriverData(t *testing.T) {
	ctx := context.Background()
	const private = "private-customer@example.test"
	var output bytes.Buffer
	base := newDatabaseLogger(log.New(&output, "", 0))
	cause := &testDriverError{errors.New("conflict for " + private), "23505"}
	err := fmt.Errorf("opening connection for %s: %w", private, cause)
	diagnostic := databaseDiagnostic{err}
	if !errors.Is(diagnostic, cause) || strings.Contains(diagnostic.Error(), private) {
		t.Fatal("diagnostic must preserve the cause without exposing its message")
	}
	for _, l := range []logger.Interface{base, base.LogMode(logger.Info)} {
		output.Reset()
		filter, ok := l.(gorm.ParamsFilter)
		if !ok {
			t.Fatal("missing GORM parameter filter")
		}
		if _, params := filter.ParamsFilter(ctx, "query", private); len(params) != 0 {
			t.Fatal("bound parameters were forwarded")
		}
		l.Trace(ctx, time.Now(), func() (string, int64) { return "INSERT " + private, 3 }, err)
		l.Error(ctx, private+" %v", err)
		l.Warn(ctx, "%s", private)
		l.Info(ctx, private)
		got := output.String()
		if strings.Contains(got, private) || strings.Count(got, "sqlstate=23505") != 2 ||
			!strings.Contains(got, "operation=INSERT") || !strings.Contains(got, "rows:3") {
			t.Errorf("unexpected diagnostic %q", got)
		}
	}
}

func TestDatabaseLoggerPreservesErrorOnlyBehavior(t *testing.T) {
	var output bytes.Buffer
	l := newDatabaseLogger(log.New(&output, "", 0))
	ignored := func() (string, int64) {
		t.Fatal("ignored query should not be formatted")
		return "", 0
	}
	ctx := context.Background()
	l.Trace(ctx, time.Now(), ignored, nil)
	l.Trace(ctx, time.Now(), ignored, fmt.Errorf("wrapped: %w", gorm.ErrRecordNotFound))
	l.LogMode(logger.Silent).Trace(ctx, time.Now(), ignored, context.Canceled)
	if output.Len() != 0 {
		t.Fatal("successful, not-found or silent queries were logged")
	}
	for _, err := range []error{
		&testDriverError{errors.New("private"), "A\n123"},
		errors.New("private driver details"),
	} {
		l.Error(ctx, "private: %v", err)
	}
	if got := output.String(); strings.Contains(got, "private") || strings.Contains(got, "sqlstate=") ||
		strings.Count(got, "database operation failed") != 2 {
		t.Fatalf("unexpected diagnostic %q", got)
	}
}
