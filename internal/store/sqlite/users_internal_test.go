package sqlite

import (
	"errors"
	"testing"
)

type fakeSQLiteCodeErr int

func (e fakeSQLiteCodeErr) Error() string { return "sqlite error" }
func (e fakeSQLiteCodeErr) Code() int     { return int(e) }

func TestIsUniqueConstraintErrorMatchesOnlyUnique(t *testing.T) {
	if !isUniqueConstraintError(fakeSQLiteCodeErr(2067)) {
		t.Fatal("expected SQLITE_CONSTRAINT_UNIQUE (2067) to match")
	}
	for _, code := range []int{19, 275, 787, 1299} {
		if isUniqueConstraintError(fakeSQLiteCodeErr(code)) {
			t.Fatalf("code %d must not be classified as UNIQUE conflict", code)
		}
	}
	if isUniqueConstraintError(errors.New("plain error")) {
		t.Fatal("plain error must not match")
	}
}
