//go:build cgo

package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageOperationRestartRecoveryResetsSendingTargets(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf([]string{"restart-mid"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	id, err := CreateMessageOperation(7, "delete", unicID, "{}", []string{"restart-mid"})
	require.NoError(t, err)
	started, err := MarkMessageOperationRunning(id)
	require.NoError(t, err)
	require.True(t, started)
	targets, err := GetPendingMessageOperationTargets(id)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.NoError(t, UpdateMessageOperationTarget(targets[0].ID, "sending", "", 1))
	ids, err := RecoverMessageOperations()
	require.NoError(t, err)
	require.Equal(t, []int64{id}, ids)
	op, targets, err := GetMessageOperationInternal(id)
	require.NoError(t, err)
	assert.Equal(t, "pending", op.Status)
	require.Len(t, targets, 1)
	assert.Equal(t, "pending", targets[0].Status)
}

func TestCreateMessageOperationRejectsActiveHistory(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf([]string{"active-mid"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	_, err = CreateMessageOperation(11, "delete", unicID, "{}", []string{"active-mid"})
	require.NoError(t, err)

	_, err = CreateMessageOperation(11, "edit", unicID, "{}", []string{"active-mid"})
	require.ErrorIs(t, err, ErrOperationActive)
}

func TestMessageOperationWithZeroTargets(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf([]string{"zero-mid"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	cancelID, err := CreateMessageOperation(10, "delete", unicID, "{}", nil)
	require.NoError(t, err)
	require.NoError(t, CancelMessageOperation(cancelID, 10))
	op, _, err := GetMessageOperationInternal(cancelID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", op.Status)

	finishID, err := CreateMessageOperation(10, "delete", unicID, "{}", nil)
	require.NoError(t, err)
	require.NoError(t, FinalizeMessageOperation(finishID, "completed", "", nil, nil))
	op, _, err = GetMessageOperationInternal(finishID)
	require.NoError(t, err)
	assert.Equal(t, "completed", op.Status)
}

func TestCountMessageOperationTargets(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf([]string{"count-a", "count-b", "count-c"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	id, err := CreateMessageOperation(9, "delete", unicID, "{}", []string{"count-a", "count-b", "count-c"})
	require.NoError(t, err)

	total, err := CountMessageOperationTargets(id)
	require.NoError(t, err)
	assert.Equal(t, 3, total)

	targets, err := GetPendingMessageOperationTargets(id)
	require.NoError(t, err)
	require.Len(t, targets, 3)
	require.NoError(t, UpdateMessageOperationTarget(targets[0].ID, "sent", "", 1))

	total, err = CountMessageOperationTargets(id)
	require.NoError(t, err)
	assert.Equal(t, 3, total, "счётчик не зависит от статуса целей")
}

func TestPartialDeleteFinalizationKeepsFailedMids(t *testing.T) {
	initTestDB(t)
	unicID, err := AddNewMessagesInf([]string{"delete-ok", "delete-failed"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	id, err := CreateMessageOperation(8, "delete", unicID, "{}", []string{"delete-ok", "delete-failed"})
	require.NoError(t, err)
	targets, err := GetPendingMessageOperationTargets(id)
	require.NoError(t, err)
	require.NoError(t, UpdateMessageOperationTarget(targets[0].ID, "sent", "", 1))
	require.NoError(t, UpdateMessageOperationTarget(targets[1].ID, "error", "temporary", 1))
	require.NoError(t, FinalizeMessageOperation(id, "partial", "", nil, nil))
	mids, err := GetMidFromAllMessages(unicID)
	require.NoError(t, err)
	assert.Equal(t, []string{"delete-failed"}, mids)
	op, _, err := GetMessageOperationInternal(id)
	require.NoError(t, err)
	assert.Equal(t, "partial", op.Status)
}
