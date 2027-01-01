package pgvector_test

import (
	"testing"

	"github.com/fakhrulfaiz/memdock/internal/vector/pgvector"
)

func TestValidateTableNameAndFormatVector(t *testing.T) {
	if got, err := pgvector.ValidateTableName(""); err != nil || got != "memdock_vectors" {
		t.Fatalf("default table: got=%q err=%v", got, err)
	}
	if _, err := pgvector.ValidateTableName("bad; DROP TABLE users;--"); err == nil {
		t.Fatalf("expected SQL injection table name to be rejected")
	}
	if got := pgvector.FormatVector([]float32{0.5, -1, 0}); got != "[0.5,-1,0]" {
		t.Fatalf("unexpected FormatVector: %q", got)
	}
}
