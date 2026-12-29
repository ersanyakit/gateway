package dbdriver

import (
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SQLite stores date values as text. Normalize both writes and query bounds
// so a change of offset cannot reorder leases, expirations or event timestamps.
type fileDialect struct{ *sqlite.Dialector }

func (d fileDialect) BindVarTo(w clause.Writer, stmt *gorm.Statement, value any) {
	if i := len(stmt.Vars) - 1; i >= 0 {
		switch v := stmt.Vars[i].(type) {
		case time.Time:
			stmt.Vars[i] = v.UTC()
		case *time.Time:
			if v != nil {
				stmt.Vars[i] = v.UTC()
			}
		}
	}
	d.Dialector.BindVarTo(w, stmt, value)
}
