package tray

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPickDirReturnsNotOKWhenAppLoopInactive(t *testing.T) {
	setPickDirLoopRunning(false)
	path, cancelled, ok, err := PickDir(context.Background(), "选择文件夹", "")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, cancelled)
	assert.Empty(t, path)
}
