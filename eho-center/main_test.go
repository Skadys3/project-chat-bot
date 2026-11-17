package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigureHTTPTransportDoesNotReplaceDefault(t *testing.T) {
	before := http.DefaultTransport

	transport, err := configureHTTPTransport()
	require.NoError(t, err)
	require.NotNil(t, transport)

	assert.True(t, before == http.DefaultTransport, "глобальный http.DefaultTransport не должен меняться")
	assert.True(t, before != transport, "для MAX нужен отдельный клон транспорта")
	require.NotNil(t, transport.TLSClientConfig)
	assert.NotNil(t, transport.TLSClientConfig.RootCAs, "корневые сертификаты должны быть заданы явно")
}
