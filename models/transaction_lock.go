package models

// TransactionLock identifies a resource whose writers must be serialized.
type TransactionLock struct {
	Key string `gorm:"size:255;primaryKey;not null;check:transaction_locks_key_length_check,length(key) <= 255"`
}
