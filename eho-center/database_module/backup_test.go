//go:build cgo

package database

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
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

func TestVacuumIntoToleratesUnsupportedChmod(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "permission", err: os.ErrPermission},
		{name: "not supported", err: syscall.ENOTSUP},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			initTestDB(t)
			dest := filepath.Join(t.TempDir(), "backup.db")
			previous := chmodFile
			chmodFile = func(string, os.FileMode) error { return tc.err }
			t.Cleanup(func() { chmodFile = previous })

			require.NoError(t, VacuumInto(dest), "chmod на drvfs не должен ломать бэкап")
			require.NoError(t, VerifyBackup(dest, testDBPassword))
		})
	}
}

func TestVacuumIntoFailsOnUnexpectedChmodError(t *testing.T) {
	initTestDB(t)
	dest := filepath.Join(t.TempDir(), "backup.db")
	previous := chmodFile
	chmodFile = func(string, os.FileMode) error { return errors.New("unexpected failure") }
	t.Cleanup(func() { chmodFile = previous })

	err := VacuumInto(dest)
	require.ErrorContains(t, err, "chmod backup")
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
	// Ошибка sqlite обёрнута вторым %w, поэтому остаётся и в тексте, и в
	// цепочке: диагностика показывает причину, classifyDatabaseOpenError
	// продолжает распознавать ErrNotADatabase.
	assert.ErrorContains(t, err, ErrNotADatabase.Error())
	assert.ErrorContains(t, err, "file is not a database")
}
