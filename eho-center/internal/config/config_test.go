package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyList(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", " 10.0.0.1, 192.168.0.0/16 ,")
	proxies, err := proxyList("TRUSTED_PROXIES")
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1", "192.168.0.0/16"}, proxies)

	t.Setenv("TRUSTED_PROXIES", "not-an-ip")
	_, err = proxyList("TRUSTED_PROXIES")
	assert.Error(t, err)

	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/33")
	_, err = proxyList("TRUSTED_PROXIES")
	assert.Error(t, err)

	t.Setenv("TRUSTED_PROXIES", "")
	proxies, err = proxyList("TRUSTED_PROXIES")
	require.NoError(t, err)
	assert.Empty(t, proxies)
}

func TestOriginList(t *testing.T) {
	t.Setenv("ALLOWED_ORIGINS", " https://Example.com , http://app.example:8080,")
	origins, err := originList("ALLOWED_ORIGINS")
	require.NoError(t, err)
	assert.Equal(t, []string{"https://example.com", "http://app.example:8080"}, origins)

	for _, raw := range []string{"ftp://example.com", "https://example.com/path", "https://example.com?x=1", "https://user@example.com"} {
		t.Setenv("ALLOWED_ORIGINS", raw)
		_, err := originList("ALLOWED_ORIGINS")
		assert.Error(t, err, "expected %q to be rejected", raw)
	}

	t.Setenv("ALLOWED_ORIGINS", "")
	origins, err = originList("ALLOWED_ORIGINS")
	require.NoError(t, err)
	assert.Empty(t, origins)
}

func TestBootstrapPasswordPath(t *testing.T) {
	t.Setenv("BOOTSTRAP_PASSWORD_FILE", "")
	t.Setenv("DB_PATH", filepath.Join("data", "eho.db"))
	assert.Equal(t, filepath.Join("data", BootstrapPasswordFile), BootstrapPasswordPath())

	t.Setenv("DB_PATH", "")
	assert.Equal(t, filepath.Join("db", BootstrapPasswordFile), BootstrapPasswordPath())

	t.Setenv("BOOTSTRAP_PASSWORD_FILE", "  /tmp/.admin-bootstrap-password  ")
	assert.Equal(t, "/tmp/.admin-bootstrap-password", BootstrapPasswordPath())

	dir := t.TempDir()
	path := filepath.Join(dir, "bootstrap")
	require.NoError(t, os.WriteFile(path, []byte("temporary\n"), 0600))
	t.Setenv("BOOTSTRAP_PASSWORD_FILE", path)
	removed, err := RemoveBootstrapPassword()
	require.NoError(t, err)
	assert.True(t, removed)
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "RemoveBootstrapPassword должен удалять файл по переопределённому пути")

	removed, err = RemoveBootstrapPassword()
	require.NoError(t, err)
	assert.False(t, removed, "повторное удаление не считается ошибкой или удалением")
}

func TestHostList(t *testing.T) {
	t.Setenv("UPLOAD_ALLOWED_HOSTS", " MAX.RU , *.max.ru , *.cdn.example ")
	hosts, err := hostList("UPLOAD_ALLOWED_HOSTS", "ignored")
	require.NoError(t, err)
	assert.Equal(t, []string{"max.ru", "*.max.ru", "*.cdn.example"}, hosts)

	for _, raw := range []string{"*", "max.ru/evil", "https://max.ru", "max.ru:443", "max.ru?x=1", "*.", "*.max..ru", " max.ru, "} {
		t.Setenv("UPLOAD_ALLOWED_HOSTS", raw)
		_, err := hostList("UPLOAD_ALLOWED_HOSTS", "ignored")
		if raw == " max.ru, " {
			require.NoError(t, err, "trailing comma is not an error")
			continue
		}
		assert.Error(t, err, "expected %q to be rejected", raw)
	}
}

func TestRateLimitConfigurationValidation(t *testing.T) {
	t.Setenv("DB_PASSWORD", "db-password")
	t.Setenv("MAX_RPS", "31")
	_, err := LoadCLI()
	require.Error(t, err, "MAX_RPS выше 30 должен ломать старт")
	assert.Contains(t, err.Error(), "MAX_RPS")
	assert.Contains(t, err.Error(), "30")

	for _, value := range []string{"0", "11"} {
		t.Setenv("MAX_RPS", "20")
		t.Setenv("SEND_CONCURRENCY", value)
		_, err = LoadCLI()
		require.Error(t, err, "SEND_CONCURRENCY=%s должен ломать старт", value)
		assert.Contains(t, err.Error(), "SEND_CONCURRENCY")
	}

	t.Setenv("SEND_CONCURRENCY", "3")
	t.Setenv("MAX_RPS_BURST", "11")
	_, err = LoadCLI()
	require.Error(t, err, "MAX_RPS_BURST выше 10 должен ломать старт")
	assert.Contains(t, err.Error(), "MAX_RPS_BURST")

	t.Setenv("MAX_RPS_BURST", "3")
	cfg, err := LoadCLI()
	require.NoError(t, err)
	assert.Equal(t, 20.0, cfg.MaxRPS)
	assert.Equal(t, 3, cfg.MaxRPSBurst)
	assert.Equal(t, 3, cfg.SendConcurrency)
}

func TestLoadCLIRequiresOnlyDatabaseSettings(t *testing.T) {
	t.Setenv("MAX_BOT_TOKEN", "")
	t.Setenv("DB_PATH", "")
	t.Setenv("DB_PASSWORD", "db-password")
	t.Setenv("HEALTH_DETAIL_TOKEN", "")

	cfg, err := LoadCLI()
	require.NoError(t, err)
	assert.Equal(t, "db-password", cfg.DBPassword)
	assert.Empty(t, cfg.MaxBotToken, "CLI-командам токен бота не нужен")
	assert.Equal(t, "db/eho.db", cfg.DBPath)

	_, err = Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MAX_BOT_TOKEN")

	t.Setenv("DB_PASSWORD", "CHANGE_ME")
	_, err = LoadCLI()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DB_PASSWORD")
}
