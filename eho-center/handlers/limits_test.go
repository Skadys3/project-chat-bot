package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnectionGuardLimitsPerUser(t *testing.T) {
	guard := newConnectionGuard()

	for i := 0; i < maxSSEConnectionsPerUser; i++ {
		require.True(t, guard.acquire(1, maxSSEConnectionsPerUser))
	}
	assert.False(t, guard.acquire(1, maxSSEConnectionsPerUser), "шестое подключение должно отклоняться")
	assert.True(t, guard.acquire(2, maxSSEConnectionsPerUser), "лимит одного пользователя не влияет на другого")

	guard.release(1)
	assert.True(t, guard.acquire(1, maxSSEConnectionsPerUser), "после закрытия поток освобождает слот")
}

func TestConnectionGuardReleaseForgetsEmptyKeys(t *testing.T) {
	guard := newConnectionGuard()
	require.True(t, guard.acquire(7, 1))
	guard.release(7)

	guard.mu.Lock()
	defer guard.mu.Unlock()
	assert.NotContains(t, guard.counts, 7)
}

func TestUploadFileRejectsMoreThanTwoConcurrent(t *testing.T) {
	uploadSlots <- struct{}{}
	uploadSlots <- struct{}{}
	t.Cleanup(func() {
		<-uploadSlots
		<-uploadSlots
	})

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/upload_file", nil)

	UploadFile(rr, req)

	assert.Equal(t, http.StatusTooManyRequests, rr.Code)
	assert.Contains(t, rr.Body.String(), "одновременных загрузок")
}
