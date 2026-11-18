//go:build cgo

package database

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVacuumIntoAndVerifyBackup(t *testing.T) {
	initTestDB(t)

	dest := filepath.Join(t.TempDir(), "backup.db")
	require.NoError(t, VacuumInto(dest))

	info, err := os.Stat(dest)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm(), "бэкап должен быть доступен только владельцу")
	}

	require.NoError(t, VerifyBackup(dest, testDBPassword))
	require.Error(t, VerifyBackup(dest, "wrong-password"), "чужой пароль не должен открывать бэкап")
}

func TestVacuumIntoRequiresOpenDatabase(t *testing.T) {
	previous := defaultDB
	defaultDB = nil
	t.Cleanup(func() { defaultDB = previous })

	err := VacuumInto(filepath.Join(t.TempDir(), "backup.db"))
	require.ErrorContains(t, err, "не инициализировано")
}

func TestVerifyBackupRejectsInvalidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.db")
	require.NoError(t, os.WriteFile(path, []byte("not a database"), 0600))

	require.Error(t, VerifyBackup(path, testDBPassword))
}

func TestOpenReportsWrongPasswordAsNotADatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wrong-password.db")
	require.NoError(t, Init(Config{Path: path, Password: testDBPassword}))
	require.NoError(t, GetDB().Close())

	err := Init(Config{Path: path, Password: "another-password"})
	require.Error(t, err, "чужой пароль не должен открывать существующую базу")
	assert.ErrorIs(t, err, ErrNotADatabase)
}
