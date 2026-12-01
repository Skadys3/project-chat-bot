package database

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeChatID(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "trims spaces", raw: "  -12345678901234  ", want: "-12345678901234"},
		{name: "short id allowed", raw: "chat-1", want: "chat-1"},
		{name: "max length", raw: strings.Repeat("a", MaxChatIDLength), want: strings.Repeat("a", MaxChatIDLength)},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "too long", raw: strings.Repeat("a", MaxChatIDLength+1), wantErr: true},
		{name: "inner space", raw: "chat 1", wantErr: true},
		{name: "control character", raw: "chat\x00id", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeChatID(tc.raw)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSplitSQLStatements(t *testing.T) {
	script := `
-- комментарий целиком
CREATE TABLE a(id INTEGER); -- хвостовой комментарий

INSERT INTO a(id) VALUES (1);
`
	statements := splitSQLStatements(script)
	require.Len(t, statements, 2)
	assert.Equal(t, "CREATE TABLE a(id INTEGER)", statements[0])
	assert.Equal(t, "INSERT INTO a(id) VALUES (1)", statements[1])
}

func TestAddColumnTarget(t *testing.T) {
	tests := []struct {
		stmt       string
		wantTable  string
		wantColumn string
		wantOK     bool
	}{
		{stmt: "ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0", wantTable: "users", wantColumn: "must_change_password", wantOK: true},
		{stmt: `ALTER TABLE "temp_storage" ADD COLUMN hash TEXT`, wantTable: "temp_storage", wantColumn: "hash", wantOK: true},
		{stmt: "CREATE TABLE users(id INTEGER)", wantOK: false},
		{stmt: "ALTER TABLE users DROP COLUMN old", wantOK: false},
	}
	for _, tc := range tests {
		table, column, ok := addColumnTarget(tc.stmt)
		assert.Equal(t, tc.wantOK, ok, tc.stmt)
		assert.Equal(t, tc.wantTable, table, tc.stmt)
		assert.Equal(t, tc.wantColumn, column, tc.stmt)
	}
}
